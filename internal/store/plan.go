package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// A plan is a proposal. The planner writes it, the owner talks about it for as long as they like, and it
// becomes steps when they accept it. The same goes for a change to a plan that is being built. Work on the
// old plan carries on until then, and what is finished stays finished.

// Choice is something the planner decided that the owner may want otherwise, such as leaving something out.
type Choice struct {
	Question  string `json:"question"`
	Recommend string `json:"recommend"` // what the plan does now
}

// Revise tells the planner what should be different, or asks it something. It answers with a plan. A finished goal
// opens again for this, and is finished again once the change is built or turned down.
func (s *Store) Revise(r Request, goal int64, text string) error {
	return s.once(r, func(t *tx) (string, error) {
		if t.halted() {
			return "", ErrHalted
		}
		var state string
		if !t.get(`SELECT state FROM goal WHERE id = ?`, []any{goal}, &state) || state == "stopped" {
			return "", ErrGone
		}
		if strings.TrimSpace(text) == "" {
			return "", fmt.Errorf("%w: say what should be different", ErrInvalid)
		}
		return t.wish(goal, text, ""), nil
	})
}

// wish gives the owner's words to the planner, whether or not the goal is finished.
func (t *tx) wish(goal int64, text, cause string) string {
	event := t.revise(goal, "human", text, cause)
	var state string
	if t.get(`SELECT state FROM goal WHERE id = ?`, []any{goal}, &state); state == "achieved" {
		t.do(`UPDATE goal SET state = 'active' WHERE id = ?`, goal)
		t.emit(Event{Type: "goal.reopened", Actor: "controller", Recipient: "human", Goal: goal, Cause: event}, body{})
	}
	return event
}

func (t *tx) revise(goal int64, actor, text, cause string) string {
	e, b := Event{Type: "revise", Actor: actor, Recipient: "planner", Goal: goal, Cause: cause}, body{"text": text}
	var state string
	busy := t.get(`SELECT id, state FROM task WHERE goal = ? AND kind = 'plan' AND state IN ('ready', 'leased', 'blocked')`, []any{goal}, &e.Task, &state)
	if state == "blocked" { // it waited for the owner, who has now spoken
		b["state"] = "ready"
	}
	event := t.emit(e, b)
	t.do(`UPDATE goal SET offer = '' WHERE id = ?`, goal) // nobody can accept what is being changed
	if state == "blocked" {
		t.do(`UPDATE task SET state = 'ready', strikes = 0, cause = ? WHERE id = ?`, event, e.Task)
	}
	if !busy { // a planner that is at work hears it
		t.replan(goal, event)
	}
	return event
}

func (t *tx) replan(goal int64, cause string) {
	t.addTask(goal, "plan", Draft{Title: "Change the plan", Proof: "The owner has an answer, and the plan follows what they said"}, cause, nil)
}

// AcceptPlan turns a plan into steps. The owner names the one they have seen, so that they never accept another.
func (s *Store) AcceptPlan(r Request, goal int64, plan string) error {
	return s.once(r, func(t *tx) (string, error) {
		if t.halted() {
			return "", ErrHalted
		}
		if err := t.offered(goal, plan); err != nil {
			return "", err
		}
		p := t.planOf(plan)
		// A step can finish while the owner is reading.
		done := ""
		for _, key := range append(p.keys(), p.Drop...) {
			var title string
			if t.get(`SELECT title FROM task WHERE id = ? AND goal = ? AND state = 'verified'`, []any{stepID(key), goal}, &title) {
				done += fmt.Sprintf(" %q (%s).", title, key)
			}
		}
		if done != "" {
			return t.revise(goal, "controller", "The owner accepted your last plan, but steps it changes or drops were finished meanwhile:"+done+" Make it again for how things are now.", ""), nil
		}
		return t.accept(goal, "human", plan, p)
	})
}

// DeclinePlan keeps the steps as they are.
func (s *Store) DeclinePlan(r Request, goal int64, plan string) error {
	return s.once(r, func(t *tx) (string, error) {
		if err := t.offered(goal, plan); err != nil {
			return "", err
		}
		if t.steps(goal) == "" {
			return "", fmt.Errorf("%w: there is no other plan. Say what should be different, or stop the goal", ErrInvalid)
		}
		event := t.emit(Event{Type: "plan.declined", Actor: "human", Recipient: "controller", Goal: goal, Cause: plan}, body{"plan": plan})
		t.do(`UPDATE goal SET offer = '' WHERE id = ?`, goal)
		t.finish(goal, event)
		return event, nil
	})
}

func (t *tx) offered(goal int64, plan string) error {
	var is string
	if !t.get(`SELECT offer FROM goal WHERE id = ? AND state = 'active'`, []any{goal}, &is) || is == "" || is != plan {
		return fmt.Errorf("%w: this plan is no longer waiting for you", ErrGone)
	}
	return nil
}

func (t *tx) accept(goal int64, actor, plan string, p Report) (string, error) {
	event := t.emit(Event{Type: "plan.accepted", Actor: actor, Recipient: "controller", Goal: goal, Cause: plan}, body{"plan": plan})
	t.do(`UPDATE goal SET offer = '' WHERE id = ?`, goal)
	if err := t.apply(goal, event, p); err != nil {
		return "", err
	}
	t.finish(goal, event)
	return event, t.err
}

func (t *tx) planOf(event string) (p Report) {
	var raw string
	t.get(`SELECT body FROM event WHERE id = ? AND type = 'plan'`, []any{event}, &raw)
	if err := json.Unmarshal([]byte(raw), &p); err != nil && t.err == nil {
		t.err = err
	}
	return p
}

func (r Report) keys() (keys []string) {
	for _, d := range r.Tasks {
		keys = append(keys, d.Key)
	}
	return keys
}

// Planners know a step by this name.
func stepKey(id int64) string { return "step-" + strconv.FormatInt(id, 10) }

func stepID(key string) int64 {
	id, _ := strconv.ParseInt(strings.TrimPrefix(key, "step-"), 10, 64)
	if stepKey(id) != key {
		return 0
	}
	return id
}

// plan records what a planner proposes. It must fit, whether or not it is accepted.
func (t *tx) plan(e Event, h holding, r Report) error {
	if r.Tasks == nil {
		r.Tasks = []Draft{}
	}
	r.Tasks = t.fresh(h.goal, r.Tasks)
	event := t.emit(e, body{"text": r.Text, "about": r.About, "tasks": r.Tasks, "drop": r.Drop, "asks": r.Asks[:min(len(r.Asks), maxAsks)]})
	changes := len(r.Tasks)+len(r.Drop) > 0
	if !changes && t.steps(h.goal) == "" {
		return fmt.Errorf("%w: a plan needs 1 to %d tasks", ErrInvalid, maxTasks)
	}
	var late bool
	if changes {
		t.do(`SAVEPOINT trial`)
		err := t.apply(h.goal, event, r)
		t.do(`ROLLBACK TO trial`)
		t.do(`RELEASE trial`)
		if err != nil {
			// Not its fault if a step was finished while it was thinking.
			for _, key := range append(r.keys(), r.Drop...) {
				late = late || t.get(`SELECT 1 FROM event WHERE type = 'task.verified' AND task = ? AND seq > (SELECT seq FROM event WHERE id = ?)`, []any{stepID(key), h.started}, new(int))
			}
			if !late {
				return err
			}
		}
	}
	t.settle(h.task, "verified", event)
	t.endRun(e.Run, "succeeded", "", event)
	if late {
		t.revise(h.goal, "controller", "A step that your last plan changes or drops was finished meanwhile. Make the plan again for how things are now.", "")
		return t.err
	}
	// Something the owner said in the last moment, which this planner has not read.
	var missed, auto bool
	t.get(`SELECT EXISTS (SELECT 1 FROM event n WHERE n.type = 'revise' AND n.task = ? AND n.seq > (SELECT seq FROM event WHERE id = ?)
	                      AND NOT EXISTS (SELECT 1 FROM event WHERE type = 'heard' AND cause = n.id AND run = ?))`, []any{h.task, h.started, e.Run}, &missed)
	t.get(`SELECT auto FROM goal WHERE id = ?`, []any{h.goal}, &auto)
	switch {
	case missed:
		t.replan(h.goal, event)
	case !changes: // it only answered
		t.finish(h.goal, event)
	case auto && !slices.ContainsFunc(r.Tasks, func(d Draft) bool { return len(d.Replaces) > 0 }): // giving up a check always needs a person
		_, err := t.accept(h.goal, "controller", event, r)
		return err
	default:
		t.do(`UPDATE goal SET offer = ? WHERE id = ?`, event, h.goal)
	}
	return t.err
}

// fresh renames new steps that have the name of a step, such as step-18 after 17 steps. Planners like to count on.
func (t *tx) fresh(goal int64, drafts []Draft) []Draft {
	drafts, name := slices.Clone(drafts), map[string]string{}
	for i, d := range drafts {
		if id := stepID(d.Key); id != 0 && !t.get(`SELECT 1 FROM task WHERE id = ? AND goal = ? AND kind = 'work' AND state <> 'abandoned'`, []any{id, goal}, new(int)) {
			name[d.Key] = "new-" + d.Key
			drafts[i].Key = name[d.Key]
		}
	}
	for i, d := range drafts {
		drafts[i].After = slices.Clone(d.After)
		for j, key := range d.After {
			if to := name[key]; to != "" {
				drafts[i].After[j] = to
			}
		}
	}
	return drafts
}

// Explain tells whoever tries a run's task next why its result was refused.
func (s *Store) Explain(run int64, why string) error {
	return s.write(func(t *tx) error {
		t.do(`UPDATE task SET finding = ? WHERE id = (SELECT task FROM run WHERE id = ? AND state = 'running')`, why, run)
		return nil
	})
}

// apply makes the steps what the plan says.
func (t *tx) apply(goal int64, cause string, p Report) error {
	if len(p.Tasks) > maxTasks {
		return fmt.Errorf("%w: a plan needs 1 to %d tasks", ErrInvalid, maxTasks)
	}
	open := func(key string) (id int64, err error) {
		var state string
		if !t.get(`SELECT id, state FROM task WHERE id = ? AND goal = ? AND kind = 'work' AND state <> 'abandoned'`, []any{stepID(key), goal}, &id, &state) {
			return 0, nil
		}
		if state == "verified" {
			return id, fmt.Errorf("%w: %q is finished, so it cannot be changed or dropped. Add a step that changes what it made", ErrInvalid, key)
		}
		return id, nil
	}
	for _, key := range p.Drop {
		id, err := open(key)
		if err == nil && id == 0 {
			err = fmt.Errorf("%w: there is no step %q to drop", ErrInvalid, key)
		}
		if err != nil {
			return err
		}
		t.cancel(id, cause)
		t.do(`UPDATE task SET state = 'abandoned', cause = ? WHERE id = ?`, cause, id)
		t.do(`DELETE FROM task_after WHERE after = ?`, id)
		t.emit(Event{Type: "task.dropped", Actor: "controller", Recipient: "human", Goal: goal, Task: id, Cause: cause}, body{"state": "abandoned"})
	}
	ids := map[string]int64{}
	for _, d := range p.Tasks {
		if d.Key == "" || d.Title == "" || d.Proof == "" || ids[d.Key] != 0 {
			return fmt.Errorf("%w: every task needs its own key, a title and a proof", ErrInvalid)
		}
		if len(d.Checks) == 0 || len(d.Checks) > maxChecks {
			return fmt.Errorf("%w: %q needs 1 to %d checks", ErrInvalid, d.Key, maxChecks)
		}
		for _, c := range d.Checks {
			if c.Name == "" || strings.TrimSpace(c.Run) == "" {
				return fmt.Errorf("%w: every check of %q needs a name and a command", ErrInvalid, d.Key)
			}
		}
		for _, r := range d.Replaces {
			if err := t.replaceable(goal, r); err != nil {
				return err
			}
		}
		after := []int64{}
		for _, key := range d.After {
			id := ids[key]
			if id == 0 {
				id, _ = open(key) // finished is fine here
			}
			if id == 0 {
				return fmt.Errorf("%w: %q must come after a task listed before it, not %q", ErrInvalid, d.Key, key)
			}
			after = append(after, id)
		}
		id, err := open(d.Key)
		if err != nil {
			return err
		}
		if id != 0 {
			t.change(goal, id, d, cause, after)
		} else {
			id = t.addTask(goal, "work", d, cause, after)
		}
		ids[d.Key] = id
	}
	// New steps cannot wait for each other in a circle, but steps that were changed could.
	var circle bool
	t.get(`WITH RECURSIVE needs (task, after) AS (SELECT task, after FROM task_after
	         UNION SELECT n.task, a.after FROM needs n JOIN task_after a ON a.task = n.after)
	       SELECT EXISTS (SELECT 1 FROM needs WHERE task = after)`, nil, &circle)
	if circle {
		return fmt.Errorf("%w: steps wait for each other in a circle", ErrInvalid)
	}
	return t.err
}

// replaceable says whether r names a check of a finished step.
func (t *tx) replaceable(goal int64, r Replaced) error {
	var raw string
	var checks []Command
	if t.get(`SELECT checks FROM task WHERE id = ? AND goal = ? AND kind = 'work' AND state = 'verified'`, []any{stepID(r.Step), goal}, &raw) {
		json.Unmarshal([]byte(raw), &checks)
	}
	if r.Why == "" || !slices.ContainsFunc(checks, func(c Command) bool { return c.Name == r.Check }) {
		return fmt.Errorf("%w: %q is not a check of a finished step %q, or it does not say why it must go", ErrInvalid, r.Check, r.Step)
	}
	return nil
}

// change rewrites a step that is not finished. Its files so far are kept for whoever does it next.
func (t *tx) change(goal, id int64, d Draft, cause string, after []int64) {
	t.cancel(id, cause)
	checks, _ := json.Marshal(d.Checks)
	t.do(`UPDATE task SET title = ?, proof = ?, checks = ?, strikes = 0, cause = ?,
	      finding = CASE work WHEN '' THEN '' ELSE 'The owner changed this step after the files in your copy were made. Keep what still fits.' END WHERE id = ?`,
		d.Title, d.Proof, string(checks), cause, id)
	t.do(`UPDATE task SET state = 'ready' WHERE id = ? AND state <> 'ready'`, id)
	t.do(`DELETE FROM task_after WHERE task = ?`, id)
	for _, a := range after {
		t.do(`INSERT OR IGNORE INTO task_after VALUES (?, ?)`, id, a)
	}
	t.emit(Event{Type: "task.changed", Actor: "controller", Recipient: "human", Goal: goal, Task: id, Cause: cause},
		body{"title": d.Title, "plain": d.Plain, "proof": d.Proof, "checks": d.Checks, "after": after, "replaces": d.Replaces, "state": "ready"})
}

// cancel ends whatever is being done on a task. The agent's process is ended by the controller, which sees
// that its run is over, and nothing it still sends is accepted.
func (t *tx) cancel(task int64, cause string) {
	for _, run := range t.list(`SELECT id FROM run WHERE task = ? AND state = 'running'`, task) {
		t.endRun(run, "cancelled", "the plan changed", cause)
	}
	t.do(`UPDATE lease SET run = NULL, fence = fence + 1 WHERE task = ? AND run IS NOT NULL`, task)
}

// finish ends a goal when every step is verified and nobody is still talking about the plan.
func (t *tx) finish(goal int64, cause string) {
	var over bool
	t.get(`SELECT offer = '' AND EXISTS (SELECT 1 FROM task WHERE goal = g.id AND kind = 'work' AND state = 'verified')
	         AND NOT EXISTS (SELECT 1 FROM task WHERE goal = g.id AND kind <> 'ask' AND state NOT IN ('verified', 'abandoned'))
	       FROM goal g WHERE id = ? AND state = 'active'`, []any{goal}, &over)
	if over && t.err == nil {
		t.do(`UPDATE goal SET state = 'achieved' WHERE id = ?`, goal)
		t.emit(Event{Type: "goal.achieved", Actor: "controller", Recipient: "human", Goal: goal, Cause: cause}, body{})
	}
}

// --- what a planner is told about the plan so far ---

func (t *tx) steps(goal int64) string {
	var b strings.Builder
	gone := t.replaced(goal, 0)
	for _, id := range t.list(`SELECT id FROM task WHERE goal = ? AND kind = 'work' AND state <> 'abandoned' ORDER BY id`, goal) {
		var title, proof, state, raw string
		t.get(`SELECT title, proof, state, checks FROM task WHERE id = ?`, []any{id}, &title, &proof, &state, &raw)
		fmt.Fprintf(&b, "%s [%s]: %s\n", stepKey(id), plainly[state], title)
		for _, a := range t.list(`SELECT after FROM task_after WHERE task = ? ORDER BY after`, id) {
			fmt.Fprintf(&b, "  after %s\n", stepKey(a))
		}
		if state != "verified" {
			fmt.Fprintf(&b, "  Done when: %s\n", proof)
		}
		var checks []Command
		if err := json.Unmarshal([]byte(raw), &checks); err != nil && t.err == nil {
			t.err = err
		}
		for _, c := range checks {
			if state == "verified" && gone[Replaced{Step: stepKey(id), Check: c.Name}] {
				continue
			}
			run := c.Run
			if state == "verified" {
				run = cut(run, 3000)
			}
			fmt.Fprintf(&b, "  Check %q: %s\n", c.Name, run)
		}
	}
	return b.String()
}

// lastOffer is the newest plan, unless it was accepted. Plans from before there was anything to accept made
// their steps at once.
func (t *tx) lastOffer(goal int64) string {
	var raw string
	var taken bool
	t.get(`SELECT body, EXISTS (SELECT 1 FROM event WHERE cause = p.id AND type IN ('plan.accepted', 'task.added') AND json_extract(body, '$.kind') IS NOT 'plan')
	       FROM event p WHERE goal = ? AND type = 'plan' ORDER BY seq DESC LIMIT 1`, []any{goal}, &raw, &taken)
	if taken {
		return ""
	}
	return raw
}

func (t *tx) talk(goal int64) (out []string) {
	for _, seq := range t.list(`SELECT seq FROM (SELECT seq FROM event WHERE goal = ? AND type IN ('revise', 'plan') ORDER BY seq DESC LIMIT 30) ORDER BY seq`, goal) {
		var kind, text, actor string
		t.get(`SELECT type, coalesce(json_extract(body, '$.text'), '') FROM event WHERE seq = ?`, []any{seq}, &kind, &text)
		t.get(`SELECT actor FROM event WHERE seq = ?`, []any{seq}, &actor)
		who := OwnerSays
		if kind == "plan" {
			who = "You: "
		} else if actor != "human" {
			who = "The harness: "
		}
		out = append(out, who+cut(text, 4000))
	}
	if len(out) == 1 && strings.HasPrefix(out[0], "You: ") { // nobody has answered it
		return nil
	}
	return out
}

// OwnerSays begins what the owner said, among the lines of a talk.
const OwnerSays = "Owner: "

const maxAsks = 6

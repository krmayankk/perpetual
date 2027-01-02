package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

func (t *tx) texts(query string, args ...any) (out []string) {
	for _, seq := range t.list(query, args...) {
		var text string
		t.get(`SELECT coalesce(json_extract(body, '$.text'), '') FROM event WHERE seq = ?`, []any{seq}, &text)
		out = append(out, text)
	}
	return out
}

func cut(s string, n int) string {
	if r := []rune(strings.TrimSpace(s)); len(r) > n {
		return string(r[:n]) + "…"
	}
	return strings.TrimSpace(s)
}

var plainly = map[string]string{"ready": "not started", "leased": "being built", "submitted": "waiting to be checked", "verifying": "being checked",
	"verified": "done, and its checks passed", "blocked": "waiting for the owner's answer", "abandoned": "stopped, or dropped from the plan"}

// status says how a goal is going, for an agent that must explain it.
func (t *tx) status(goal int64) string {
	var b strings.Builder
	var state, plan string
	var micros int64
	t.get(`SELECT state FROM goal WHERE id = ?`, []any{goal}, &state)
	t.get(`SELECT coalesce(sum(s.micros), 0) FROM spend s JOIN run r ON r.id = s.run JOIN task k ON k.id = r.task WHERE k.goal = ?`, []any{goal}, &micros)
	fmt.Fprintf(&b, "The goal is %s. $%.2f is used or set aside for it, at list prices.\n", state, dollars(micros))
	if t.get(`SELECT 1 FROM goal WHERE id = ? AND auto = 1`, []any{goal}, new(int)) {
		b.WriteString("The owner chose that plans, and changes to them, count at once, without their OK.\n")
	}
	if t.get(`SELECT body FROM event WHERE goal = ? AND type = 'plan' AND json_array_length(body, '$.tasks') > 0 ORDER BY seq DESC LIMIT 1`, []any{goal}, &plan) {
		var p struct {
			Text  string
			About *About
		}
		json.Unmarshal([]byte(plan), &p)
		if a := p.About; a != nil {
			fmt.Fprintf(&b, "\nWhat is being built: %s. %s\nWhat it is good for: %s\nExample: %s\nHow to try it: %s\n", a.Name, a.What, a.Helps, a.Story, a.Try)
		}
		fmt.Fprintf(&b, "\nThe planner's reasons: %s\n\nSteps:\n", p.Text)
	} else {
		b.WriteString("\nThere is no plan yet.\n")
	}
	if t.get(`SELECT offer FROM goal WHERE id = ? AND offer <> ''`, []any{goal}, &plan) {
		b.WriteString("(The planner's latest plan is waiting for the owner to accept it. Until then these steps count, if there are any.)\n")
		p := t.planOf(plan)
		fmt.Fprintf(&b, "\nThe plan that waits: %s\n", cut(p.Text, 2000))
		for _, d := range p.Tasks {
			fmt.Fprintf(&b, "- %s: %s\n", d.Title, cut(d.Proof, 400))
		}
		for _, key := range p.Drop {
			fmt.Fprintf(&b, "- It drops %s\n", key)
		}
		for _, a := range p.Asks {
			fmt.Fprintf(&b, "- It asks the owner: %s It recommends: %s\n", a.Question, a.Recommend)
		}
		b.WriteString("\nSteps that count now:\n")
	}
	for i, id := range t.list(`SELECT id FROM task k WHERE goal = ? AND kind = 'work' AND NOT EXISTS (SELECT 1 FROM event WHERE task = k.id AND type = 'task.dropped') ORDER BY id`, goal) {
		var title, state, finding string
		var strikes int
		t.get(`SELECT title, state, strikes, finding FROM task WHERE id = ?`, []any{id}, &title, &state, &strikes, &finding)
		fmt.Fprintf(&b, "%d. %s: %s", i+1, title, plainly[state])
		if strikes > 0 && state != "verified" {
			fmt.Fprintf(&b, ". Times it was sent back: %d. The last reason: %s", strikes, cut(finding, 500))
		}
		b.WriteString("\n")
	}
	for _, id := range t.list(`SELECT id FROM task WHERE goal = ? AND kind <> 'ask' AND state NOT IN ('verified', 'abandoned') ORDER BY id`, goal) {
		b.WriteString(t.tries(id))
	}
	for _, id := range t.list(`SELECT id FROM task WHERE goal = ? AND kind <> 'ask' AND state = 'blocked' ORDER BY id`, goal) {
		var title, why, need, details string
		t.get(`SELECT t.title, json_extract(e.body, '$.why'), json_extract(e.body, '$.need') || ' ' || coalesce(json_extract(e.body, '$.recommend'), ''), coalesce(json_extract(e.body, '$.details'), '') FROM task t JOIN event e ON e.id = t.cause WHERE t.id = ?`,
			[]any{id}, &title, &why, &need, &details)
		fmt.Fprintf(&b, "\n%s %q: %s %s\nDetails: %s\n", Waiting, title, cut(why, 1000), cut(need, 1000), cut(details, 3000))
	}
	for _, id := range t.list(`SELECT r.id FROM run r JOIN task t ON t.id = r.task WHERE t.goal = ? AND t.kind <> 'ask' AND r.state = 'running' ORDER BY r.id`, goal) {
		var agent, title, since string
		t.get(`SELECT r.agent, t.title, e.at FROM run r JOIN task t ON t.id = r.task JOIN event e ON e.id = r.started WHERE r.id = ?`, []any{id}, &agent, &title, &since)
		fmt.Fprintf(&b, "\n%s has been working on %q since %s. The last things it said or ran, oldest first:\n", agent, title, since)
		for _, says := range t.texts(`SELECT seq FROM (SELECT seq FROM event WHERE run = ? AND type = 'progress' ORDER BY seq DESC LIMIT 12) ORDER BY seq`, id) {
			b.WriteString("- " + cut(says, 400) + "\n")
		}
	}
	var now, head string
	t.get(`SELECT strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`, nil, &now)
	t.get(`SELECT head FROM goal WHERE id = ?`, []any{goal}, &head)
	fmt.Fprintf(&b, "\nIt is now %s.\n", now)
	var db string
	t.get(`SELECT file FROM pragma_database_list WHERE name = 'main'`, nil, &db)
	if head != "" && db != "" {
		fmt.Fprintf(&b, "The owner can copy the finished files with: git clone %s %s\n", filepath.Join(filepath.Dir(db), "projects", fmt.Sprint(goal)+".git"), "~/project-"+fmt.Sprint(goal))
	}
	return b.String()
}

// Waiting starts the line about a step that waits for the owner.
const Waiting = "Waiting for the owner, in"

// tries says how the runs of an unfinished step ended, and what the last one did before that.
func (t *tx) tries(task int64) string {
	var b strings.Builder
	var title, doing string
	t.get(`SELECT title FROM task WHERE id = ?`, []any{task}, &title)
	ended := t.list(`SELECT id FROM (SELECT id FROM run WHERE task = ? AND state NOT IN ('running', 'succeeded') ORDER BY id DESC LIMIT 5) ORDER BY id`, task)
	for _, run := range ended {
		var agent, from, to, why string
		t.get(`SELECT r.agent, a.at, z.at, coalesce(json_extract(z.body, '$.why'), '') FROM run r JOIN event a ON a.id = r.started JOIN event z ON z.run = r.id AND z.type = 'run.ended'
		       WHERE r.id = ?`, []any{run}, &agent, &from, &to, &why)
		fmt.Fprintf(&b, "\n%s worked on %q from %s to %s and did not finish: %s\n", agent, title, from, to, cut(why, 1000))
	}
	if t.get(`SELECT state FROM task WHERE id = ? AND state <> 'leased'`, []any{task}, &doing) && len(ended) > 0 {
		b.WriteString("The last things it said, ran or saw, oldest first:\n")
		for _, x := range t.texts(`SELECT seq FROM (SELECT seq FROM event WHERE run = ? AND type IN ('progress', 'output') ORDER BY seq DESC LIMIT 14) ORDER BY seq`, ended[len(ended)-1]) {
			b.WriteString("- " + cut(x, 500) + "\n")
		}
	}
	return b.String()
}

// unfinished is the one step that waits for the owner, if it has files: the guide can look at them to say what is wrong.
func (t *tx) unfinished(goal int64) (title, work string) {
	if stuck := t.list(`SELECT id FROM task WHERE goal = ? AND kind = 'work' AND state = 'blocked' AND work <> ''`, goal); len(stuck) == 1 {
		t.get(`SELECT title, work FROM task WHERE id = ?`, []any{stuck[0]}, &title, &work)
	}
	return title, work
}

// earlier is the conversation so far: what the owner said to anybody, and what came back. Oldest first, without the
// message that is being answered.
func (t *tx) earlier(goal, task int64) (out []string) {
	for _, seq := range t.list(`SELECT seq FROM (SELECT e.seq FROM event e LEFT JOIN task k ON k.id = e.task WHERE e.goal = ?
	             AND e.type IN ('ask', 'reply', 'note', 'revise', 'answer', 'heard', 'plan', 'plan.accepted', 'plan.declined', 'task.blocked')
	             AND coalesce(k.title, '') <> ? AND (e.type NOT IN ('note', 'revise') OR e.actor = 'human')
	             AND NOT EXISTS (SELECT 1 FROM event c WHERE c.id = e.cause AND c.type = 'reply')
	             AND e.seq < (SELECT max(seq) FROM event WHERE type = 'ask' AND id = (SELECT cause FROM event WHERE task = ? AND type = 'task.added'))
	             ORDER BY e.seq DESC LIMIT 40) ORDER BY seq`, goal, programTitle, task) {
		var kind, actor, text string
		t.get(`SELECT type, actor, coalesce(json_extract(body, '$.text'), '') || ' ' || coalesce(json_extract(body, '$.need'), '') FROM event WHERE seq = ?`, []any{seq}, &kind, &actor, &text)
		who := "The owner"
		switch kind {
		case "reply":
			who = "You"
		case "plan", "heard":
			who = actor
		case "task.blocked":
			who = "A step stopped and asked"
		case "plan.accepted", "plan.declined":
			text = "(" + strings.Replace(kind, "plan.", "", 1) + " the plan)"
		}
		if text = cut(text, 2000); text != "" {
			out = append(out, who+": "+text)
		}
	}
	return out
}

// resume returns the last things said about a task whose last run did not finish it, or nothing if
// its files are a finished try.
func (t *tx) resume(task int64) []string {
	var run int64
	if !t.get(`SELECT run FROM (SELECT type, run FROM event WHERE task = ? AND type IN ('saved', 'handoff') ORDER BY seq DESC LIMIT 1)
	           WHERE type = 'saved'`, []any{task}, &run) {
		return nil
	}
	out := t.texts(`SELECT seq FROM (SELECT seq FROM event WHERE run = ? AND type = 'progress' ORDER BY seq DESC LIMIT 15) ORDER BY seq`, run)
	for i := range out {
		out[i] = cut(out[i], 1000)
	}
	return append(out, "(It stopped here.)")
}

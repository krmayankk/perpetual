package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func draft(key string, after ...string) Draft {
	return Draft{Key: key, Title: strings.ToUpper(key), Proof: key + " works", Checks: []Command{{Name: "c " + key, Run: "true # " + key}}, After: after}
}

func offerOf(t *testing.T, s *Store) (id string) {
	t.Helper()
	must(t, s.db.QueryRow(`SELECT offer FROM goal WHERE id = 1`).Scan(&id))
	return id
}

func kinds(t *testing.T, s *Store, kind string) (n int) {
	t.Helper()
	events, err := s.Events(0, 1000)
	must(t, err)
	for _, e := range events {
		if e.Type == kind {
			n++
		}
	}
	return n
}

// discussed is a goal whose first plan, A and then B, was accepted. A is task 2 and B is task 3.
func discussed(t *testing.T) (*Store, func() Request) {
	s, n := open(t), 0
	req := func() Request { n++; return Request{"t", fmt.Sprint(n)} }
	must(t, s.DiscussGoal(req(), "g"))
	accept(t, s, next(t, s, "planner"), plan)
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	return s, req
}

func TestNothingIsBuiltBeforeTheOwnerAcceptsThePlan(t *testing.T) {
	s, n := open(t), 0
	req := func() Request { n++; return Request{"t", fmt.Sprint(n)} }
	must(t, s.DiscussGoal(req(), "g"))
	accept(t, s, next(t, s, "planner"), plan)
	if g, _ := s.Next("w", "worker", time.Minute); g != nil {
		t.Fatal("work started without an OK")
	}
	seen := offerOf(t, s)

	must(t, s.Revise(req(), 1, "leave out b"))
	if err := s.AcceptPlan(req(), 1, seen); !errors.Is(err, ErrGone) {
		t.Fatal("a plan that is being changed was accepted:", err)
	}
	g := next(t, s, "planner")
	if want := []string{"You: ", "Owner: leave out b"}; !slices.Equal(g.Brief.Talk, want) || !strings.Contains(g.Brief.Offer, `"B"`) || g.Brief.Steps != "" {
		t.Fatalf("the planner was told %q, %s, %q", g.Brief.Talk, g.Brief.Offer, g.Brief.Steps)
	}
	accept(t, s, g, Report{Type: "plan", Text: "ok", Tasks: []Draft{draft("a")}})
	if err := s.AcceptPlan(req(), 1, seen); !errors.Is(err, ErrGone) {
		t.Fatal("the owner accepted a plan they had not seen:", err)
	}
	if err := s.DeclinePlan(req(), 1, offerOf(t, s)); !errors.Is(err, ErrInvalid) {
		t.Fatal("there was no other plan to keep:", err)
	}
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), pass)
	if got := state(t, s, "goal", 1); got != "achieved" {
		t.Fatal(got)
	}
}

func TestAChangeStopsOnlyTheStepsItTouches(t *testing.T) {
	s, req := discussed(t)
	accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), pass)
	b := next(t, s, "worker")
	if done, err := s.Accept(b.Run, b.Fence, Report{Type: "saved", Work: "half"}); done || err != nil {
		t.Fatal(done, err)
	}

	must(t, s.Revise(req(), 1, "b should be blue, and add c"))
	p := next(t, s, "planner")
	if !strings.Contains(p.Brief.Steps, "step-2 [done") || !strings.Contains(p.Brief.Steps, "step-3 [being built]: B\n  after step-2") {
		t.Fatal(p.Brief.Steps)
	}
	blue := draft("step-3", "step-2")
	blue.Title = "Blue B"
	accept(t, s, p, Report{Type: "plan", Text: "ok", Tasks: []Draft{blue, draft("c", "step-3")}})
	must(t, s.Renew(b.Run, b.Fence, time.Minute)) // until it is accepted, the old plan counts

	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	if _, err := s.Accept(b.Run, b.Fence, Report{Type: "handoff", Work: "old"}); !errors.Is(err, ErrStale) {
		t.Fatal("work on the old step was taken:", err)
	}
	again := next(t, s, "worker")
	if again.Task != 3 || again.Brief.Task != "Blue B" || again.Work != "half" || again.Brief.Attempt != 1 || !strings.Contains(again.Brief.Finding, "changed this step") {
		t.Fatalf("%+v", again)
	}
	if state(t, s, "task", 2) != "verified" || state(t, s, "task", 5) != "ready" {
		t.Fatal("the other steps are not as they should be")
	}
	if g, _ := s.Next("w2", "worker", time.Minute); g != nil {
		t.Fatal("C did not wait for B")
	}
}

func TestDroppingTheLastOpenStepsFinishesTheGoal(t *testing.T) {
	s, req := discussed(t)
	accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), pass)
	must(t, s.Revise(req(), 1, "that is enough"))
	accept(t, s, next(t, s, "planner"), Report{Type: "plan", Text: "ok", Drop: []string{"step-3"}})
	b := next(t, s, "worker") // it carries on until then, and may even finish
	if state(t, s, "goal", 1) != "active" {
		t.Fatal("finished without the OK")
	}
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	if got := state(t, s, "goal", 1); got != "achieved" {
		t.Fatal(got)
	}
	if err := s.Renew(b.Run, b.Fence, time.Minute); !errors.Is(err, ErrStale) {
		t.Fatal("its worker was not stopped:", err)
	}
}

func TestDecliningKeepsTheStepsAndAnswersChangeNothing(t *testing.T) {
	s, req := discussed(t)
	must(t, s.Revise(req(), 1, "why b?"))
	accept(t, s, next(t, s, "planner"), Report{Type: "plan", Text: "because"})
	if offerOf(t, s) != "" {
		t.Fatal("an answer waits for an OK")
	}
	must(t, s.Revise(req(), 1, "drop b"))
	accept(t, s, next(t, s, "planner"), Report{Type: "plan", Text: "ok", Drop: []string{"step-3"}})
	for range 2 { // the goal cannot end while the owner is deciding
		accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
		accept(t, s, next(t, s, "verifier"), pass)
	}
	if got := state(t, s, "goal", 1); got != "active" {
		t.Fatal(got)
	}
	must(t, s.DeclinePlan(req(), 1, offerOf(t, s)))
	if got := state(t, s, "goal", 1); got != "achieved" {
		t.Fatal(got)
	}
}

// A step can be finished while the planner is thinking, and while the owner is reading.
func TestAStepThatIsFinishedMeanwhileIsKept(t *testing.T) {
	for _, when := range []string{"thinking", "reading"} {
		s, req := discussed(t)
		finish := func() {
			accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
			accept(t, s, next(t, s, "verifier"), pass)
		}
		must(t, s.Revise(req(), 1, "drop a"))
		p := next(t, s, "planner")
		if when == "thinking" {
			finish()
		}
		alone := draft("step-3")
		accept(t, s, p, Report{Type: "plan", Text: "ok", Tasks: []Draft{alone}, Drop: []string{"step-2"}})
		if when == "reading" {
			finish()
			must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
		}
		if state(t, s, "task", 2) != "verified" || offerOf(t, s) != "" || kinds(t, s, "task.dropped") != 0 {
			t.Fatal(when, "finished work was dropped, or the old plan can still be accepted")
		}
		if g := next(t, s, "planner"); g.Brief.Attempt != 1 || !strings.Contains(g.Brief.Talk[len(g.Brief.Talk)-1], "The harness: ") {
			t.Fatalf("%s: %+v", when, g.Brief)
		}
	}
}

func TestAMessageThatThePlannerDidNotReadIsNotLost(t *testing.T) {
	s, n := open(t), 0
	req := func() Request { n++; return Request{"t", fmt.Sprint(n)} }
	must(t, s.DiscussGoal(req(), "g"))
	g := next(t, s, "planner")
	must(t, s.Revise(req(), 1, "make it red"))
	notes, err := s.Notes(1, g.Task, g.Noted)
	if err != nil || len(notes) != 1 {
		t.Fatal(notes, err)
	}
	accept(t, s, g, plan)
	if offerOf(t, s) != "" {
		t.Fatal("a plan that missed a message can be accepted")
	}
	g = next(t, s, "planner")
	must(t, s.Revise(req(), 1, "and round"))
	notes, _ = s.Notes(1, g.Task, g.Noted)
	if _, err := s.Accept(g.Run, g.Fence, Report{Type: "heard", Note: notes[0].ID}); err != nil {
		t.Fatal(err)
	}
	accept(t, s, g, plan)
	if offerOf(t, s) == "" {
		t.Fatal("it had read everything")
	}
}

func TestImpossibleChangesAreRefused(t *testing.T) {
	s, req := discussed(t)
	accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), pass)
	must(t, s.Revise(req(), 1, "x"))
	g := next(t, s, "planner")
	before, _ := s.Events(0, 1000)
	for what, r := range map[string]Report{
		"drops finished work":         {Drop: []string{"step-2"}},
		"changes finished work":       {Tasks: []Draft{draft("step-2")}},
		"drops what is not there":     {Drop: []string{"step-9"}},
		"waits for what is not there": {Tasks: []Draft{draft("c", "step-9")}},
		"drops the plan itself":       {Drop: []string{"step-1"}},
		"goes in a circle":            {Tasks: []Draft{draft("c", "step-3"), draft("step-3", "c")}},
		"waits for itself":            {Tasks: []Draft{draft("step-3", "step-3")}},
		"waits for what it dropped":   {Drop: []string{"step-3"}, Tasks: []Draft{draft("c", "step-3")}},
		"has a step without a check":  {Tasks: []Draft{{Key: "c", Title: "C", Proof: "p"}}},
		"names a step in another way": {Drop: []string{"step-03"}},
	} {
		r.Type = "plan"
		if _, err := s.Accept(g.Run, g.Fence, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("a plan that %s: %v", what, err)
		}
	}
	if after, _ := s.Events(0, 1000); len(after) != len(before) {
		t.Fatal("a refused plan left something behind")
	}
}

func TestPlansFromOlderDataCanBeChanged(t *testing.T) {
	s := planned(t) // whose steps came straight from the plan, as they used to
	if offerOf(t, s) != "" || kinds(t, s, "plan.accepted") != 1 {
		t.Fatal("a goal that needs no OK did not accept its plan by itself")
	}
	must(t, s.Revise(Request{"t", "2"}, 1, "drop b"))
	g := next(t, s, "planner")
	if g.Brief.Offer != "" {
		t.Fatal("an accepted plan was called a proposal")
	}
	accept(t, s, g, Report{Type: "plan", Text: "ok", Drop: []string{"step-3"}})
	if got := state(t, s, "task", 3); got != "abandoned" {
		t.Fatal(got)
	}
}

func finished(t *testing.T) (*Store, func() Request) {
	s, req := discussed(t)
	for range 2 {
		accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
		accept(t, s, next(t, s, "verifier"), pass)
	}
	if got := state(t, s, "goal", 1); got != "achieved" {
		t.Fatal(got)
	}
	return s, req
}

func TestAFinishedProjectCanBeExtended(t *testing.T) {
	s, req := finished(t)
	must(t, s.Revise(req(), 1, "add c"))
	p := next(t, s, "planner")
	if p.Head != "v" || strings.Count(p.Brief.Steps, "[done") != 2 || p.Brief.Offer != "" {
		t.Fatalf("the planner cannot see what is there: %+v", p)
	}
	accept(t, s, p, Report{Type: "plan", Text: "ok", Tasks: []Draft{draft("c", "step-3")}})
	if g, _ := s.Next("w", "worker", time.Minute); g != nil {
		t.Fatal("work started without an OK")
	}
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	w := next(t, s, "worker")
	if w.Head != "v" || len(w.Brief.Keep) != 2 {
		t.Fatalf("it does not build on what was finished, or may break it: %+v", w)
	}
	accept(t, s, w, Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), pass)
	if state(t, s, "goal", 1) != "achieved" || kinds(t, s, "goal.achieved") != 2 {
		t.Fatal("it is not finished again")
	}
}

func TestAFinishedProjectStaysFinishedWithoutAChange(t *testing.T) {
	for _, how := range []string{"only a question", "turned down", "stopped while planning", "stopped while building", "everything stopped"} {
		s, req := finished(t)
		must(t, s.Revise(req(), 1, "x"))
		p := next(t, s, "planner")
		change := Report{Type: "plan", Text: "ok", Tasks: []Draft{draft("c")}}
		switch how {
		case "only a question":
			accept(t, s, p, Report{Type: "plan", Text: "because"})
		case "turned down":
			accept(t, s, p, change)
			must(t, s.DeclinePlan(req(), 1, offerOf(t, s)))
		case "stopped while planning":
			must(t, s.Kill(req(), 1))
		default:
			accept(t, s, p, change)
			must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
			w := next(t, s, "worker")
			if how == "everything stopped" {
				must(t, s.Kill(req(), 0))
				must(t, s.Release(req()))
			} else {
				must(t, s.Kill(req(), 1))
			}
			if _, err := s.Accept(w.Run, w.Fence, Report{Type: "handoff", Work: "w"}); !errors.Is(err, ErrStale) {
				t.Fatal(how, "work arrived after the stop:", err)
			}
		}
		if got := state(t, s, "goal", 1); got != "achieved" || state(t, s, "task", 3) != "verified" {
			t.Fatal(how, got)
		}
		for _, role := range []string{"planner", "worker", "verifier"} {
			if g, _ := s.Next("x", role, time.Minute); g != nil {
				t.Fatal(how, "there is still something to do for the", role)
			}
		}
		must(t, s.Revise(req(), 1, "again")) // and it can be changed later
		next(t, s, "planner")
	}
}

func TestAStoppedGoalStaysStopped(t *testing.T) {
	s, req := discussed(t)
	must(t, s.Kill(req(), 1))
	if err := s.Revise(req(), 1, "go on"); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
}

// After 17 steps a planner calls the next one step-18. That is a new step, whatever else has the number 18.
func TestAPlannerMayCountOn(t *testing.T) {
	s, req := finished(t)
	must(t, s.Revise(req(), 1, "more"))
	p := next(t, s, "planner")
	key := func(n int64) string { return stepKey(p.Task + n) }
	accept(t, s, p, Report{Type: "plan", Text: "ok", Tasks: []Draft{draft(key(0), "step-3"), draft(key(1), key(0))}})
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	for range 2 {
		accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
		accept(t, s, next(t, s, "verifier"), pass)
	}
	if state(t, s, "goal", 1) != "achieved" {
		t.Fatal("the new steps were not built")
	}
}

func TestARefusedPlanSaysWhy(t *testing.T) {
	s, req := finished(t)
	must(t, s.Revise(req(), 1, "more"))
	p := next(t, s, "planner")
	must(t, s.Explain(p.Run, "it did not fit"))
	must(t, s.Fail(p.Run, "failed", "it did not fit"))
	if again := next(t, s, "planner"); again.Brief.Finding != "it did not fit" {
		t.Fatalf("%+v", again.Brief)
	}
}

// You type, and it reaches whoever can do something about it, word for word.
func TestAMessageFindsItsWay(t *testing.T) {
	last := func(s *Store, kind string) (e Event) {
		events, err := s.Events(0, 1e6)
		must(t, err)
		for _, x := range events {
			if x.Type == kind {
				e = x
			}
		}
		return e
	}
	s, req := finished(t)
	must(t, s.Say(req(), 1, "add c"))
	g := next(t, s, "guide")
	if !g.Brief.Route || g.Brief.Question != "add c" {
		t.Fatalf("%+v", g.Brief)
	}
	if _, err := s.Accept(g.Run, g.Fence, Report{Type: "reply", Text: "ok", To: "workers"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("a hint for a finished project: ", err)
	}
	accept(t, s, g, Report{Type: "reply", Text: "The planner has it", To: "planner"})
	if e := last(s, "revise"); e.Actor != "human" || !strings.Contains(string(e.Body), `"text":"add c"`) || state(t, s, "goal", 1) != "active" {
		t.Fatalf("%+v %s", e, e.Body)
	}
	if p := next(t, s, "planner"); !strings.Contains(strings.Join(p.Brief.Talk, "\n"), "add c") {
		t.Fatalf("%+v", p.Brief)
	}
	must(t, s.Say(req(), 1, "use short names"))
	accept(t, s, next(t, s, "guide"), Report{Type: "reply", Text: "They have it", To: "workers"})
	if e := last(s, "note"); !strings.Contains(string(e.Body), "use short names") {
		t.Fatalf("%s", e.Body)
	}
}

// A guide cannot start anything with a plain question, whatever it has read.
func TestOnlyAMessageOfThatKindIsPassedOn(t *testing.T) {
	s, req := finished(t)
	must(t, s.Ask(req(), 1, "how?"))
	g := next(t, s, "guide")
	if _, err := s.Accept(g.Run, g.Fence, Report{Type: "reply", Text: "x", To: "planner"}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	must(t, s.Kill(req(), 1))
	if state(t, s, "goal", 1) != "achieved" || kinds(t, s, "revise") != 0 {
		t.Fatal("something was started")
	}
}

// clashing is a finished project with a new step that fails a check of an old one.
func clashing(t *testing.T) (*Store, func() Request, func() *Grant) {
	s, req := finished(t)
	must(t, s.Revise(req(), 1, "add c"))
	d := draft("c")
	d.Checks = []Command{{Name: "own", Run: "own"}}
	accept(t, s, next(t, s, "planner"), Report{Type: "plan", Text: "ok", Tasks: []Draft{d}})
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	return s, req, func() *Grant {
		t.Helper()
		accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
		return next(t, s, "verifier")
	}
}

func failOld(g *Grant) Report {
	r := Report{Type: "verdict", Work: "v", Checks: []Check{{Name: "own", OK: true}}}
	for i, c := range g.Brief.Keep {
		r.Checks = append(r.Checks, Check{Name: c.Name, OK: i > 0, Output: "counts eight, found thirteen"})
	}
	return r
}

// The same old check failing twice is a contradiction. The planner proposes to give it up, and only the owner can agree.
func TestAContradictionGoesToThePlannerAndThenTheOwner(t *testing.T) {
	s, req, checked := clashing(t)
	v := checked()
	accept(t, s, v, failOld(v))
	v = checked()
	old := v.Brief.Keep[0].Name
	accept(t, s, v, failOld(v))
	if g, _ := s.Next("w", "worker", time.Minute); g != nil {
		t.Fatal("it is tried a third time")
	}
	p := next(t, s, "planner")
	talk := strings.Join(p.Brief.Talk, "\n")
	if !strings.Contains(talk, "counts eight, found thirteen") || !strings.Contains(p.Brief.Steps, fmt.Sprintf("Check %q", old)) {
		t.Fatalf("the planner does not see what clashes: %s\n%s", talk, p.Brief.Steps)
	}
	var step, key string
	must(t, s.db.QueryRow(`SELECT 'step-' || max(id) FROM task WHERE kind = 'work'`).Scan(&key))
	must(t, s.db.QueryRow(`SELECT 'step-' || min(id) FROM task WHERE kind = 'work' AND checks LIKE '%"' || ? || '"%'`, old).Scan(&step))
	d := draft(key)
	for _, bad := range []Replaced{{step, old, ""}, {step, "no such check", "x"}, {key, "own", "x"}} {
		d.Replaces = []Replaced{bad}
		if _, err := s.Accept(p.Run, p.Fence, Report{Type: "plan", Text: "ok", Tasks: []Draft{d}}); !errors.Is(err, ErrInvalid) {
			t.Fatal(bad, err)
		}
	}
	d.Replaces = []Replaced{{step, old, "There are more than eight now."}}
	must(t, s.write(func(t *tx) error { t.do(`UPDATE goal SET auto = 1`); return nil }))
	accept(t, s, p, Report{Type: "plan", Text: "ok", Tasks: []Draft{d}})
	if g, _ := s.Next("w", "worker", time.Minute); g != nil {
		t.Fatal("a check was given up without the owner")
	}
	must(t, s.AcceptPlan(req(), 1, offerOf(t, s)))
	v = checked()
	if len(v.Brief.Keep) != 1 || v.Brief.Keep[0].Name == old {
		t.Fatalf("%+v", v.Brief.Keep)
	}
	accept(t, s, v, Report{Type: "verdict", Pass: true, Work: "v", Checks: []Check{{Name: "c", OK: true}}})
	if state(t, s, "goal", 1) != "achieved" {
		t.Fatal("it is not finished")
	}
	must(t, s.Revise(req(), 1, "more")) // and it stays given up
	if p = next(t, s, "planner"); strings.Contains(p.Brief.Steps, fmt.Sprintf("Check %q: old", old)) {
		t.Fatal("the planner still sees it")
	}
}

// A worker may say so at once. If the planner's change did not help, the owner is asked instead of going round.
func TestAWorkerReportsAContradictionOnce(t *testing.T) {
	s, _, _ := clashing(t)
	says := Report{Type: "stuck", To: "planner", Text: "Both cannot be true.", Need: "Which one?"}
	accept(t, s, next(t, s, "worker"), says)
	p := next(t, s, "planner")
	must(t, s.write(func(t *tx) error { t.do(`UPDATE goal SET auto = 1`); return nil })) // nobody is asked in between
	var key string
	must(t, s.db.QueryRow(`SELECT 'step-' || max(id) FROM task WHERE kind = 'work'`).Scan(&key))
	accept(t, s, p, Report{Type: "plan", Text: "ok", Tasks: []Draft{draft(key)}})
	accept(t, s, next(t, s, "worker"), says)
	if g, _ := s.Next("p", "planner", time.Minute); g != nil {
		t.Fatal("it goes round in a circle")
	}
}

// The guide may have misunderstood, so agreeing to a plan or answering a step only offers a button.
func TestAnAgreementOrAnAnswerIsOnlyOffered(t *testing.T) {
	s, req := finished(t)
	ask := func(text, to string) (*Grant, error) {
		t.Helper()
		must(t, s.Say(req(), 1, text))
		g := next(t, s, "guide")
		_, err := s.Accept(g.Run, g.Fence, Report{Type: "reply", Text: "ok", To: to})
		return g, err
	}
	for _, to := range []string{"accept", "step"} {
		if _, err := ask("yes", to); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s, though nothing waits: %v", to, err)
		}
		must(t, s.Kill(req(), 1)) // that question
	}
	must(t, s.Revise(req(), 1, "add c"))
	d := draft("c")
	d.Title, d.Checks = "Add the letter c", []Command{{Name: "own", Run: "own"}}
	accept(t, s, next(t, s, "planner"), Report{Type: "plan", Text: "because", Tasks: []Draft{d}})
	offer := offerOf(t, s)
	g, err := ask("yes, go ahead", "accept")
	must(t, err)
	if !strings.Contains(g.Brief.Status, "Add the letter c") {
		t.Errorf("the guide does not know the plan that waits: %s", g.Brief.Status)
	}
	if _, err := ask("what does it do?", ""); err != nil || offerOf(t, s) != offer || kinds(t, s, "plan.accepted") != 1 {
		t.Fatal("talking about the plan changed something", err)
	}
	must(t, s.AcceptPlan(req(), 1, offer))
	var w *Grant
	for range maxStrikes {
		w = next(t, s, "worker")
		for _, r := range []Report{{Type: "saved", Work: "half"}, {Type: "progress", Text: "sawing wood"}} {
			if _, err := s.Accept(w.Run, w.Fence, r); err != nil {
				t.Fatal(err)
			}
		}
		must(t, s.Fail(w.Run, "failed", "the saw broke"))
	}
	g, err = ask("use the other saw", "step")
	must(t, err)
	for _, want := range []string{"the saw broke", "sawing wood", Waiting, "unfinished files"} {
		if !strings.Contains(g.Brief.Status, want) {
			t.Errorf("the guide is not told %q in %s", want, g.Brief.Status)
		}
	}
	if err := s.AnswerTo(req(), w.Task, "an older question", "yes"); !errors.Is(err, ErrGone) {
		t.Error("it answered a question that the owner had not seen", err)
	}
	if g.Work != "half" || state(t, s, "task", w.Task) != "blocked" || kinds(t, s, "answer") != 0 {
		t.Errorf("work %q, %s", g.Work, state(t, s, "task", w.Task))
	}
}

package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func next(t *testing.T, s *Store, role string) *Grant {
	t.Helper()
	g, err := s.Next(role+"-1", role, time.Minute)
	must(t, err)
	if g == nil {
		t.Fatalf("nothing for the %s", role)
	}
	return g
}

func accept(t *testing.T, s *Store, g *Grant, r Report) {
	t.Helper()
	if done, err := s.Accept(g.Run, g.Fence, r); err != nil || !done {
		t.Fatalf("%s: done=%v err=%v", r.Type, done, err)
	}
}

var (
	checks = []Command{{Name: "c", Run: "true"}}
	plan   = Report{Type: "plan", Tasks: []Draft{{Key: "a", Title: "A", Proof: "a works", Checks: checks},
		{Key: "b", Title: "B", Proof: "b works", Checks: []Command{{Name: "b", Run: "true # b"}}, After: []string{"a"}}}}
	pass = Report{Type: "verdict", Pass: true, Work: "v", Checks: []Check{{Name: "c", OK: true}}}
	fail = Report{Type: "verdict", Checks: []Check{{Name: "c", Output: "boom"}}}
)

func planned(t *testing.T) *Store {
	s := open(t)
	must(t, s.AddGoal(Request{"t", "1"}, "g"))
	accept(t, s, next(t, s, "planner"), plan)
	return s
}

func state(t *testing.T, s *Store, table string, id int64) (v string) {
	t.Helper()
	must(t, s.db.QueryRow(`SELECT state FROM `+table+` WHERE id = ?`, id).Scan(&v))
	return v
}

func TestAGoalIsPlannedBuiltRejectedFixedAndAchieved(t *testing.T) {
	s := planned(t)
	a := next(t, s, "worker")
	if g, _ := s.Next("worker-2", "worker", time.Minute); g != nil {
		t.Fatal("B started before A was verified")
	}
	accept(t, s, a, Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), fail)
	again := next(t, s, "worker")
	if again.Task != a.Task || again.Brief.Attempt != 2 || !strings.Contains(again.Brief.Finding, "boom") {
		t.Fatalf("the worker was not told what went wrong: %+v", again.Brief)
	}
	accept(t, s, again, Report{Type: "handoff", Work: "w"})
	check := next(t, s, "verifier")
	if check.Brief.Finding != "" {
		t.Fatal("the verifier should not see past findings")
	}
	accept(t, s, check, pass)
	accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
	accept(t, s, next(t, s, "verifier"), pass)
	if got := state(t, s, "goal", 1); got != "achieved" {
		t.Fatal(got)
	}
}

// I1: a state change and its event commit together, or neither does.
func TestI1AtomicHistory(t *testing.T) {
	s := planned(t)
	g := next(t, s, "worker")
	before, _ := s.Events(0, 1000)
	_, err := s.db.Exec(`CREATE TRIGGER sabotage BEFORE UPDATE OF state ON run BEGIN SELECT RAISE(ABORT, 'disk on fire'); END`)
	must(t, err)
	if _, err := s.Accept(g.Run, g.Fence, Report{Type: "handoff", Work: "w"}); err == nil {
		t.Fatal("expected the write to fail")
	}
	after, _ := s.Events(0, 1000)
	if len(after) != len(before) || state(t, s, "task", g.Task) != "leased" {
		t.Fatal("part of a failed change was kept")
	}
	for _, q := range []string{`UPDATE event SET type = 'x'`, `DELETE FROM event`} {
		if _, err := s.db.Exec(q); err == nil {
			t.Fatalf("history was changed by %s", q)
		}
	}
}

func TestIllegalTransitionsAreRefusedByTheDatabase(t *testing.T) {
	s := planned(t)
	for _, q := range []string{`UPDATE task SET state = 'verified' WHERE id = 2`, `UPDATE task SET state = 'ready' WHERE id = 1`,
		`UPDATE run SET state = 'running'`, `UPDATE goal SET state = 'nonsense'`, `UPDATE lease SET fence = 0`} {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("allowed: %s", q)
		}
	}
}

// I2: one holder at a time, and a former holder's result is rejected.
func TestI2OneHolder(t *testing.T) {
	s := planned(t)
	slow, err := s.Next("worker-1", "worker", time.Millisecond)
	must(t, err)
	time.Sleep(5 * time.Millisecond)
	if _, err := s.Accept(slow.Run, slow.Fence, Report{Type: "handoff", Work: "w"}); !errors.Is(err, ErrStale) {
		t.Fatal("an expired lease still worked:", err)
	}
	must(t, s.Fail(slow.Run, "lost", "went quiet"))
	quick := next(t, s, "worker")
	if quick.Task != slow.Task || quick.Fence <= slow.Fence {
		t.Fatalf("%+v then %+v", slow, quick)
	}
	for _, fence := range []int64{slow.Fence, quick.Fence} {
		if _, err := s.Accept(slow.Run, fence, Report{Type: "handoff", Work: "w"}); !errors.Is(err, ErrStale) {
			t.Fatal("the former holder's result was accepted:", err)
		}
	}
	accept(t, s, quick, Report{Type: "handoff", Work: "w"})
}

func TestI2ManyAgentsAskingAtOnceNeverShareATask(t *testing.T) {
	s := open(t)
	for i := range 20 {
		must(t, s.AddGoal(Request{"t", fmt.Sprint(i)}, "g"))
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	seen := map[int64]bool{}
	for i := range 8 {
		wg.Go(func() {
			for {
				g, err := s.Next(fmt.Sprint("planner-", i), "planner", time.Minute)
				if err != nil {
					t.Error(err)
				}
				if g == nil {
					return
				}
				mu.Lock()
				if seen[g.Task] {
					t.Errorf("task %d handed out twice", g.Task)
				}
				seen[g.Task] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != 20 {
		t.Fatalf("%d of 20 tasks handed out", len(seen))
	}
}

// I3: the same request twice changes state once.
func TestI3ExactlyOnceEffect(t *testing.T) {
	s := open(t)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := s.AddGoal(Request{"page", "same"}, "g"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	must(t, s.AddGoal(Request{"page", "other"}, "g"))
	var goals int
	must(t, s.db.QueryRow(`SELECT count(*) FROM goal`).Scan(&goals))
	if goals != 2 {
		t.Fatalf("%d goals from 2 requests", goals)
	}
}

// I5: a worker cannot judge, plan, or do anything but its own job.
func TestI5Separation(t *testing.T) {
	s := planned(t)
	w := next(t, s, "worker")
	for _, r := range []Report{pass, plan, {Type: "nonsense"}} {
		if _, err := s.Accept(w.Run, w.Fence, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("a worker sent %q: %v", r.Type, err)
		}
	}
	accept(t, s, w, Report{Type: "handoff", Work: "w"})
	v := next(t, s, "verifier")
	lie := Report{Type: "verdict", Pass: true, Checks: fail.Checks}
	for _, r := range []Report{lie, {Type: "verdict", Pass: true, Work: "v"}, {Type: "verdict", Pass: true, Checks: pass.Checks}} {
		if _, err := s.Accept(v.Run, v.Fence, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("a pass without passing checks was accepted: %v", err)
		}
	}
}

func TestBadPlansLeaveNothingBehind(t *testing.T) {
	for name, tasks := range map[string][]Draft{
		"empty":       nil,
		"no check":    {{Key: "a", Title: "A", Proof: "p"}},
		"blank check": {{Key: "a", Title: "A", Proof: "p", Checks: []Command{{Name: "x", Run: " "}}}},
		"no proof":    {{Key: "a", Title: "A", Checks: checks}},
		"loop":        {{Key: "a", Title: "A", Proof: "p", Checks: checks, After: []string{"b"}}, {Key: "b", Title: "B", Proof: "p", Checks: checks, After: []string{"a"}}},
		"same key":    {{Key: "a", Title: "A", Proof: "p", Checks: checks}, {Key: "a", Title: "B", Proof: "p", Checks: checks}},
	} {
		s := open(t)
		must(t, s.AddGoal(Request{"t", "1"}, "g"))
		g := next(t, s, "planner")
		if _, err := s.Accept(g.Run, g.Fence, Report{Type: "plan", Tasks: tasks}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
		var n int
		must(t, s.db.QueryRow(`SELECT count(*) FROM task`).Scan(&n))
		if n != 1 {
			t.Errorf("%s: left %d tasks", name, n)
		}
	}
}

// I4: only what was checked becomes the project, and only together with everything verified before it.
func TestI4WhatWasCheckedIsWhatCounts(t *testing.T) {
	s := open(t)
	must(t, s.AddGoal(Request{"t", "1"}, "g"))
	accept(t, s, next(t, s, "planner"), Report{Type: "plan", Tasks: []Draft{{Key: "a", Title: "A", Proof: "p", Checks: checks}, {Key: "b", Title: "B", Proof: "p", Checks: []Command{{Name: "b", Run: "true # b"}}}}})
	a, b := next(t, s, "worker"), next(t, s, "worker")
	accept(t, s, a, Report{Type: "handoff", Work: "a"})
	accept(t, s, b, Report{Type: "handoff", Work: "b"})
	va, vb := next(t, s, "verifier"), next(t, s, "verifier")
	if va.Work != "a" || vb.Work != "b" || va.Head != "" {
		t.Fatalf("%+v %+v", va, vb)
	}
	accept(t, s, va, Report{Type: "verdict", Pass: true, Work: "a", Checks: pass.Checks})
	accept(t, s, vb, Report{Type: "verdict", Pass: true, Work: "b", Checks: pass.Checks}) // checked without a
	if state(t, s, "task", b.Task) != "submitted" {
		t.Fatal("work counted that was never checked together with the rest")
	}
	vb = next(t, s, "verifier")
	if vb.Head != "a" || vb.Brief.Attempt != 1 || len(vb.Brief.Keep) != 1 || len(va.Brief.Keep) != 0 {
		t.Fatalf("%+v", vb)
	}
	must(t, s.Clashed(vb, []string{"f"}))
	again := next(t, s, "worker")
	if again.Work != "" || again.Brief.Attempt != 1 || !strings.Contains(again.Brief.Finding, "in f") {
		t.Fatalf("%+v", again)
	}
	accept(t, s, again, Report{Type: "handoff", Work: "b2"})
	accept(t, s, next(t, s, "verifier"), Report{Type: "verdict", Pass: true, Work: "ab", Checks: pass.Checks})
	if heads, _ := s.Heads(); heads[1] != "ab" || state(t, s, "goal", 1) != "achieved" {
		t.Fatal(heads)
	}
}

func TestDataFromBeforeFilesStillOpens(t *testing.T) {
	s := planned(t)
	for _, q := range []string{`ALTER TABLE goal DROP COLUMN head`, `ALTER TABLE task DROP COLUMN checks`, `ALTER TABLE task DROP COLUMN work`, `ALTER TABLE run DROP COLUMN base`} {
		_, err := s.db.Exec(q)
		must(t, err)
	}
	old, err := Open(s.Home)
	must(t, err)
	defer old.Close()
	next(t, old, "worker")
}

// I6: after a kill commits, nothing starts and no result counts.
func TestI6StopWins(t *testing.T) {
	s := planned(t)
	w := next(t, s, "worker")
	must(t, s.Kill(Request{"t", "k"}, 0))
	if _, err := s.Accept(w.Run, w.Fence, Report{Type: "handoff", Work: "w"}); !errors.Is(err, ErrStale) {
		t.Fatal("a stopped run's result counted:", err)
	}
	if err := s.Attach(w, 1); !errors.Is(err, ErrStale) {
		t.Fatal("a stopped run was allowed to begin:", err)
	}
	if err := s.AddGoal(Request{"t", "2"}, "g"); !errors.Is(err, ErrHalted) {
		t.Fatal(err)
	}
	must(t, s.Release(Request{"t", "r"}))
	if g, _ := s.Next("worker-1", "worker", time.Minute); g != nil {
		t.Fatal("a stopped goal came back")
	}
	must(t, s.AddGoal(Request{"t", "2"}, "a refused request can be tried again"))
}

func TestI6KillingOneGoalLeavesTheOtherAlone(t *testing.T) {
	s := open(t)
	must(t, s.AddGoal(Request{"t", "1"}, "one"))
	must(t, s.AddGoal(Request{"t", "2"}, "two"))
	one, two := next(t, s, "planner"), next(t, s, "planner")
	must(t, s.Kill(Request{"t", "k"}, 1))
	if _, err := s.Accept(one.Run, one.Fence, plan); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	accept(t, s, two, plan)
	if err := s.Kill(Request{"t", "k2"}, 1); !errors.Is(err, ErrGone) {
		t.Fatal("killed twice:", err)
	}
}

// An agent that cannot finish within the rules has an honest way out, in every role.
func TestStuckAsksTheOwnerAndTheAnswerPutsItBack(t *testing.T) {
	stuck := Report{Type: "stuck", Text: "it needs a password I was not given", Need: "another way in"}
	s := open(t)
	must(t, s.AddGoal(Request{"t", "1"}, "g"))
	for i, step := range []struct {
		role string
		then Report
	}{{"planner", plan}, {"worker", Report{Type: "handoff", Work: "w"}}, {"verifier", pass}} {
		g := next(t, s, step.role)
		if !strings.Contains(g.Brief.Rules, "safe, lawful and honest") || !strings.Contains(g.Brief.Rules, "stuck") {
			t.Fatal("the rules are missing from the brief")
		}
		if _, err := s.Accept(g.Run, g.Fence, Report{Type: "stuck"}); !errors.Is(err, ErrInvalid) {
			t.Fatal("stuck without a reason:", err)
		}
		accept(t, s, g, stuck)
		if got := state(t, s, "task", g.Task); got != "blocked" {
			t.Fatal(got)
		}
		if again, _ := s.Next("x", step.role, time.Minute); again != nil {
			t.Fatal("it was handed out before the owner answered")
		}
		must(t, s.Answer(Request{"a", fmt.Sprint(i)}, g.Task, "use the test account"))
		g = next(t, s, step.role)
		if g.Brief.Attempt != 1 || !strings.Contains(strings.Join(g.Brief.Notes, ""), "test account") {
			t.Fatalf("stopping was held against it, or the answer was lost: %+v", g.Brief)
		}
		accept(t, s, g, step.then)
	}
	if g := next(t, s, "worker"); len(g.Brief.Notes) != 0 {
		t.Fatal("an answer about one task reached another")
	}
	if err := s.Answer(Request{"a", "late"}, 2, "x"); !errors.Is(err, ErrGone) {
		t.Fatal("answered a task that is not blocked:", err)
	}
}

func TestRejectedTooOftenGoesBackToTheWorkerOnceAnswered(t *testing.T) {
	s := planned(t)
	for range maxStrikes {
		accept(t, s, next(t, s, "worker"), Report{Type: "handoff", Work: "w"})
		accept(t, s, next(t, s, "verifier"), fail)
	}
	must(t, s.Answer(Request{"a", "1"}, 2, "try again"))
	next(t, s, "worker")
}

func TestThreeStrikesAsksAPerson(t *testing.T) {
	s := planned(t)
	for range maxStrikes {
		g := next(t, s, "worker")
		must(t, s.Fail(g.Run, "failed", "crashed"))
	}
	if got := state(t, s, "task", 2); got != "blocked" {
		t.Fatal(got)
	}
	lost := planned(t)
	for range maxStrikes + 2 {
		must(t, lost.Fail(next(t, lost, "worker").Run, "lost", "we restarted"))
	}
	if got := state(t, lost, "task", 2); got != "ready" {
		t.Fatal("being cut off by us counted against the task:", got)
	}
}

// Random histories: rebuild every state from events alone and compare with the tables. This is
// what lets the page trust the event stream.
func TestEventsAloneExplainTheState(t *testing.T) {
	for seed := range int64(30) {
		rng := rand.New(rand.NewSource(seed))
		s := open(t)
		var live []*Grant
		offer := func(goal int64) (id string) {
			s.db.QueryRow(`SELECT offer FROM goal WHERE id = ?`, goal).Scan(&id)
			return id
		}
		for i := range 200 {
			req, goal := Request{"t", fmt.Sprint(i)}, 1+rng.Int63n(5)
			switch n := rng.Intn(26); {
			case n < 2 && rng.Intn(2) == 0:
				s.DiscussGoal(req, "g")
			case n < 2:
				s.AddGoal(req, "g")
			case n >= 24:
				s.Revise(req, goal, "x")
			case n >= 21:
				s.AcceptPlan(req, goal, offer(goal))
			case n == 20:
				s.DeclinePlan(req, goal, offer(goal))
			case n == 2 && rng.Intn(4) == 0:
				s.Kill(req, 0)
			case n == 3:
				s.Kill(req, 1+rng.Int63n(5))
			case n == 4:
				s.Release(req)
			case n == 5:
				s.Answer(req, 1+rng.Int63n(20), "x")
			case n < 12:
				role := []string{"planner", "worker", "verifier"}[rng.Intn(3)]
				if g, err := s.Next(role, role, time.Minute); err != nil {
					t.Fatal(err)
				} else if g != nil {
					live = append(live, g)
				}
			case len(live) > 0:
				g := live[rng.Intn(len(live))] // often one that already ended
				r := map[string]Report{"planner": plan, "worker": {Type: "handoff", Work: "w"}, "verifier": pass}[g.Brief.Role]
				if g.Brief.Role == "verifier" && rng.Intn(2) == 0 {
					r = fail
				}
				if keys := stepID1.FindAllString(g.Brief.Steps, -1); g.Brief.Role == "planner" && len(keys) > 0 {
					key := keys[rng.Intn(len(keys))]
					r = []Report{{Type: "plan", Text: "only an answer"}, {Type: "plan", Drop: []string{key}},
						{Type: "plan", Tasks: []Draft{{Key: key, Title: "changed", Proof: "p", Checks: checks}, {Key: "new", Title: "N", Proof: "p", Checks: checks, After: []string{key}}}}}[rng.Intn(3)]
				}
				if rng.Intn(6) == 0 {
					r = Report{Type: "stuck", Text: "x", Need: "y"}
				}
				if rng.Intn(4) == 0 {
					s.Fail(g.Run, []string{"failed", "lost"}[rng.Intn(2)], "x")
				} else if _, err := s.Accept(g.Run, g.Fence, r); err != nil && !errors.Is(err, ErrStale) && !errors.Is(err, ErrInvalid) {
					t.Fatal(seed, err)
				}
			}
		}
		want := map[string]string{}
		for _, table := range []string{"goal", "task", "run"} {
			rows, err := s.db.Query(`SELECT id, state FROM ` + table)
			must(t, err)
			for rows.Next() {
				var id int64
				var st string
				must(t, rows.Scan(&id, &st))
				want[fmt.Sprint(table, id)] = st
			}
			rows.Close()
		}
		rows, err := s.db.Query(`SELECT id, offer FROM goal`)
		must(t, err)
		for rows.Next() {
			var id int64
			var plan string
			must(t, rows.Scan(&id, &plan))
			want[fmt.Sprint("offer", id)] = plan
		}
		rows.Close()
		events, err := s.Events(0, 1e6)
		must(t, err)
		got := fold(events)
		for k, v := range want {
			if k0 := got[k]; k0 != v {
				t.Fatalf("seed %d: %s is %q, but its events say %q", seed, k, v, k0)
			}
		}
	}
}

var stepID1 = regexp.MustCompile(`step-\d+`)

// fold is the same reading of events that the page does in ui.html.
func fold(events []Event) map[string]string {
	st, goalOf := map[string]string{}, map[string]int64{}
	for _, e := range events {
		var b struct {
			State string `json:"state"`
			Pass  bool   `json:"pass"`
			Brief Brief  `json:"brief"`
			Tasks []Draft
			Drop  []string
		}
		json.Unmarshal(e.Body, &b)
		goal, task, run := fmt.Sprint("goal", e.Goal), fmt.Sprint("task", e.Task), fmt.Sprint("run", e.Run)
		if e.Task != 0 {
			goalOf[task] = e.Goal
		}
		offer := fmt.Sprint("offer", e.Goal)
		if e.Type == "task.added" && e.Cause == st[offer] { // it led to steps, or the planner has to think again
			st[offer] = ""
		}
		switch e.Type {
		case "goal.added":
			st[goal] = "active"
		case "revise", "plan.accepted", "plan.declined":
			st[offer] = ""
		}
		switch e.Type {
		case "goal.reopened":
			st[goal] = "active"
		case "goal.achieved":
			st[goal] = "achieved"
		case "goal.stopped":
			st[goal], st[offer] = b.State, ""
			for k, g := range goalOf {
				if g == e.Goal && st[k] != "verified" {
					st[k] = "abandoned"
				}
			}
		case "task.added":
			st[task] = "ready"
		case "run.started":
			st[run], st[task] = "running", "leased"
			if b.Brief.Role == "verifier" {
				st[task] = "verifying"
			}
		case "run.ended":
			st[run] = b.State
		case "plan":
			st[task] = "verified"
			if len(b.Tasks)+len(b.Drop) > 0 {
				st[offer] = e.ID
			}
		case "reply", "task.verified":
			st[task] = "verified"
		case "handoff":
			st[task] = "submitted"
		case "task.returned", "task.blocked", "answer", "pages.saved", "task.stopped", "task.changed", "task.dropped", "revise":
			if b.State != "" {
				st[task] = b.State
			}
		}
	}
	return st
}

// next, for tests that expect work.
func mustNext(t *testing.T, s *Store, role string) *Grant {
	t.Helper()
	g, err := s.Next(role, role, time.Minute)
	if err != nil || g == nil {
		t.Fatal(role, g, err)
	}
	return g
}

func TestAQuestionIsAnsweredAndChangesNothing(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := 0
	req := func() Request { n++; return Request{"t", fmt.Sprint(n)} }
	accept := func(g *Grant, r Report) {
		t.Helper()
		if _, err := s.Accept(g.Run, g.Fence, r); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (st string) { s.db.QueryRow(`SELECT state FROM goal WHERE id = 1`).Scan(&st); return }
	if err := s.Ask(req(), 1, "x"); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
	s.AddGoal(req(), "g")
	check := []Command{{Name: "c", Run: "true"}}
	accept(mustNext(t, s, "planner"), Report{Type: "plan", Text: "because", About: &About{Name: "Thing", What: "w"}, Tasks: []Draft{{Key: "a", Title: "First step", Proof: "p", Checks: check}}})
	w := mustNext(t, s, "worker")
	accept(w, Report{Type: "progress", Text: "sawing wood"})
	s.Ask(req(), 1, "what is going on?")
	g := mustNext(t, s, "guide")
	for _, want := range []string{"Thing", "First step: being built", "sawing wood", "$0.00"} {
		if !strings.Contains(g.Brief.Status, want) {
			t.Errorf("the guide is not told %q in %s", want, g.Brief.Status)
		}
	}
	if g.Brief.Question != "what is going on?" {
		t.Errorf("%+v", g.Brief)
	}
	for _, r := range []Report{{Type: "handoff", Work: "x"}, {Type: "plan"}, {Type: "verdict", Pass: true}, {Type: "look", URLs: []string{"https://a.b"}}, {Type: "reply", Text: " "}} {
		if _, err := s.Accept(g.Run, g.Fence, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("a guide sent %q: %v", r.Type, err)
		}
	}
	accept(g, Report{Type: "reply", Text: "sawing"})
	if _, err := s.Accept(w.Run, w.Fence, Report{Type: "reply", Text: "x"}); !errors.Is(err, ErrInvalid) {
		t.Error("a worker answered as the guide")
	}
	// A question that is still open does not hold up the goal, and can be asked after it.
	s.Ask(req(), 1, "second")
	accept(w, Report{Type: "handoff", Work: "abc"})
	accept(mustNext(t, s, "verifier"), Report{Type: "verdict", Pass: true, Work: "abc", Checks: []Check{{Name: "c", OK: true}}})
	if state() != "achieved" {
		t.Fatal(state())
	}
	g = mustNext(t, s, "guide")
	if !strings.HasSuffix(strings.Join(g.Brief.Earlier, "|"), "|The owner: what is going on?|You: sawing") || !strings.Contains(g.Brief.Status, "git clone") {
		t.Errorf("%+v", g.Brief)
	}
	// Stopping everything also stops an answer about a goal that has ended.
	if err := s.Kill(req(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(g.Run, g.Fence, Report{Type: "reply", Text: "late"}); !errors.Is(err, ErrStale) {
		t.Error(err)
	}
	if state() != "achieved" {
		t.Error("an achieved goal became", state())
	}
	if err := s.Ask(req(), 1, "x"); !errors.Is(err, ErrHalted) {
		t.Error(err)
	}
	events, _ := s.Events(0, 1000)
	if st := fold(events); st["goal1"] != "achieved" || st["task4"] != "abandoned" {
		t.Error(st)
	}
}

func TestOlderDataLearnsAboutQuestions(t *testing.T) {
	home := t.TempDir()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	s.AddGoal(Request{"t", "1"}, "g")
	mustNext(t, s, "planner")
	// Make the table as it was.
	for _, q := range []string{`PRAGMA foreign_keys = OFF`, `PRAGMA writable_schema = ON`,
		`UPDATE sqlite_master SET sql = replace(sql, '(''plan'', ''work'', ''ask'')', '(''plan'', ''work'')') WHERE name = 'task'`, `PRAGMA writable_schema = OFF`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	for range 2 { // the second time there is nothing to do
		if s, err = Open(home); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE task SET state = 'verifying' WHERE id = 1`); err == nil {
			t.Error("the rules on tasks are gone")
		}
		if _, err := s.db.Exec(`INSERT INTO task_after VALUES (1, 99)`); err == nil {
			t.Error("references are not checked")
		}
		var running, kept int
		s.db.QueryRow(`SELECT count(*) FROM run r JOIN lease l ON l.run = r.id JOIN task t ON t.id = r.task WHERE t.state = 'leased'`).Scan(&running)
		s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE sql LIKE '%task_new%'`).Scan(&kept)
		if running != 1 || kept != 0 {
			t.Error("the data changed", running, kept)
		}
		if err := s.Ask(Request{"t", "2"}, 1, "q"); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}

// What the owner reads first is short, whatever an agent writes, and nothing it wrote is lost.
func TestAQuestionToTheOwnerIsShort(t *testing.T) {
	long := strings.Repeat("all about engine/tree_test.go ", 100)
	q := Report{Problem: "4 known failures", Text: long, Need: "Log them?", Recommend: "Log them and carry on.", Details: "more"}.question()
	if q["problem"] != "4 known failures" || q["recommend"] != "Log them and carry on." || len(q["text"].(string)) > 310 {
		t.Errorf("%+v", q)
	}
	if d := q["details"].(string); !strings.Contains(d, strings.TrimSpace(long)) || !strings.HasSuffix(d, "more") {
		t.Errorf("details: %s", d)
	}
	if q = (Report{Recommend: long}).question(); q["recommend"] != "" || !strings.Contains(q["details"].(string), strings.TrimSpace(long)) {
		t.Error("half an instruction could be sent")
	}
}

func TestAUsedUpBudgetAsksOnceAndRaisingItCarriesOn(t *testing.T) {
	s := open(t)
	must(t, s.SetBudget(Request{"t", "b"}, 1000))
	must(t, s.AddGoal(Request{"t", "1"}, "g"))
	g := next(t, s, "planner")
	id, err := s.Reserve(g.Run, g.Fence, 900)
	must(t, err)
	must(t, s.Settle(id, Usage{Micros: 900}))
	_, err = s.Reserve(g.Run, g.Fence, 200)
	if !errors.Is(err, ErrBudget) {
		t.Fatal(err)
	}
	must(t, s.Fail(g.Run, "failed", "it ended without a result: "+err.Error()))
	for _, wrong := range []int64{0, -5, maxBudget + 1} {
		if err := s.SetBudget(Request{"t", fmt.Sprint(wrong)}, wrong); !errors.Is(err, ErrInvalid) {
			t.Errorf("a budget of %d: %v", wrong, err)
		}
	}
	must(t, s.SetBudget(Request{"t", "2"}, 900)) // still nothing left
	if got := state(t, s, "task", g.Task); got != "blocked" {
		t.Fatal(got)
	}
	must(t, s.SetBudget(Request{"t", "3"}, 2000))
	if g = next(t, s, "planner"); g.Brief.Attempt != 1 {
		t.Errorf("it counted as attempt %d", g.Brief.Attempt)
	}
	if _, err := s.Reserve(g.Run, g.Fence, 200); err != nil {
		t.Error(err)
	}
}

func TestANoteReachesOnlyWhomItIsFor(t *testing.T) {
	s := open(t)
	n := 0
	note := func(goal, task int64, text string) error {
		n++
		return s.AddNote(Request{"t", fmt.Sprint("note", n)}, goal, task, text)
	}
	texts := func(goal, task, after int64) (out []string) {
		notes, err := s.Notes(goal, task, after)
		must(t, err)
		for _, n := range notes {
			out = append(out, n.Text)
		}
		return out
	}
	must(t, s.AddGoal(Request{"t", "1"}, "one"))
	must(t, s.AddGoal(Request{"t", "2"}, "two"))
	must(t, note(1, 0, "before"))
	g := mustNext(t, s, "planner")
	if !slices.Equal(g.Brief.Notes, []string{"before"}) || texts(g.Goal, g.Task, g.Noted) != nil {
		t.Error("a note in the brief is sent again", g.Brief.Notes)
	}
	accept(t, s, g, Report{Type: "plan", Tasks: []Draft{{Key: "a", Title: "a", Proof: "p", Checks: []Command{{"c", "true"}}}, {Key: "b", Title: "b", Proof: "p", Checks: []Command{{"c", "true"}}}}})
	one, two := mustNext(t, s, "worker"), mustNext(t, s, "worker")
	must(t, note(1, 0, "all"))
	must(t, note(1, one.Task, "only one"))
	if got := texts(1, one.Task, one.Noted); !slices.Equal(got, []string{"all", "only one"}) {
		t.Error(got)
	}
	if got := texts(1, two.Task, two.Noted); !slices.Equal(got, []string{"all"}) {
		t.Error(got)
	}
	if got := texts(2, 0, 0); got != nil {
		t.Error("the other goal got", got)
	}
	notes, _ := s.Notes(1, one.Task, one.Noted)
	if done, err := s.Accept(one.Run, one.Fence, Report{Type: "heard", Note: notes[1].ID, Text: "ok"}); done || err != nil {
		t.Error("answering ended the run:", done, err)
	}
	if _, err := s.Accept(two.Run, two.Fence, Report{Type: "heard", Note: notes[1].ID}); !errors.Is(err, ErrInvalid) {
		t.Error("it answered a note for somebody else:", err)
	}
	// The next one to try gets what was said to the last, and only that.
	must(t, s.Fail(one.Run, "lost", "x"))
	must(t, s.Fail(two.Run, "lost", "x"))
	for range 2 {
		g, want := mustNext(t, s, "worker"), []string{"before", "all"}
		if g.Task == one.Task {
			want = append(want, "only one")
		}
		if !slices.Equal(g.Brief.Notes, want) {
			t.Error(g.Task, g.Brief.Notes)
		}
	}
	if err := note(2, one.Task, "x"); !errors.Is(err, ErrGone) {
		t.Error("a task of another goal:", err)
	}
	must(t, s.Kill(Request{"t", "k"}, 1))
	if err := note(1, one.Task, "x"); !errors.Is(err, ErrGone) {
		t.Error("a stopped goal:", err)
	}
}

// Running out of time says nothing about the work, so it is not a failure. But it does not go on for ever by itself.
func TestATaskThatNeedsMoreTimeCarriesOnAndThenAsksPlainly(t *testing.T) {
	s := planned(t)
	for round := range 2 {
		for i := range maxStrikes {
			g := next(t, s, "worker")
			if g.Brief.Attempt != 1 {
				t.Errorf("round %d, run %d: it counted as attempt %d", round, i, g.Brief.Attempt)
			}
			must(t, s.Fail(g.Run, Late, "45 minutes"))
		}
		if g, _ := s.Next("worker-1", "worker", time.Minute); g != nil {
			t.Fatal("it went on without asking")
		}
		events, _ := s.Events(0, 1000)
		last := events[len(events)-1]
		for _, want := range []string{"needs more time", "No check has failed", KeepGoing} {
			if last.Type != "task.blocked" || !strings.Contains(string(last.Body), want) {
				t.Errorf("%s does not say %q: %s", last.Type, want, last.Body)
			}
		}
		must(t, s.Answer(Request{"t", fmt.Sprint("a", round)}, last.Task, KeepGoing))
	}
	if g := next(t, s, "worker"); !strings.Contains(strings.Join(g.Brief.Notes, "\n"), KeepGoing) {
		t.Errorf("the next worker does not know: %+v", g.Brief)
	}
}

// A planner keeps no files, so its lost tries count. But the question says that it was the time.
func TestAPlannerThatNeedsMoreTimeSaysSo(t *testing.T) {
	s := open(t)
	must(t, s.AddGoal(Request{"t", "1"}, "g"))
	for range maxStrikes {
		must(t, s.Fail(next(t, s, "planner").Run, Late, "45 minutes"))
	}
	events, _ := s.Events(0, 1000)
	if last := events[len(events)-1]; last.Type != "task.blocked" || !strings.Contains(string(last.Body), "needs more time") {
		t.Errorf("%s %s", last.Type, last.Body)
	}
}

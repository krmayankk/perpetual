package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// I8: end the real harness at random moments, over and over. After every crash history is intact,
// and in the end every goal is achieved with no finished work lost or done twice.
//
// PERPETUAL_CRASHES sets how many crashes; CI runs 1,000.
func TestI8CrashSafety(t *testing.T) {
	total, _ := strconv.Atoi(os.Getenv("PERPETUAL_CRASHES"))
	if total == 0 {
		total = 160
	}
	binary := filepath.Join(t.TempDir(), "perpetual")
	if out, err := exec.Command("go", "build", "-o", binary, "../../cmd/perpetual").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	const lanes = 8
	var cut, agents atomic.Int64
	t.Cleanup(func() {
		t.Logf("in all: %d runs cut off and redone, %d agents ended", cut.Load(), agents.Load())
		if cut.Load() == 0 || agents.Load() == 0 {
			t.Error("the crashes missed everything, so this proved nothing")
		}
	})
	for lane := range lanes {
		t.Run(fmt.Sprint("lane ", lane), func(t *testing.T) {
			t.Parallel()
			crashLane(t, binary, total/lanes, int64(lane), &cut, &agents)
		})
	}
}

func crashLane(t *testing.T, binary string, crashes int, seed int64, cut, killed *atomic.Int64) {
	rng := rand.New(rand.NewSource(seed))
	home := t.TempDir()
	var before []Event
	asked := 1 // goals asked for so far; each is asked for again until the harness confirms it
	confirmed := false
	busy, lost, agents, goals := 0, 0, 0, 0

	// Only while the harness is down: it reads events and then tables, and a write could land in between.
	check := func() {
		t.Helper()
		s, err := Open(home)
		must(t, err)
		defer s.Close()
		events, err := s.Events(0, 1e6)
		must(t, err)
		for i, e := range before {
			if i >= len(events) || events[i].ID != e.ID || !bytes.Equal(events[i].Body, e.Body) {
				t.Fatalf("event %d is gone or changed after a crash", e.Seq)
			}
		}
		before = events
		says := fold(events)
		for _, table := range []string{"goal", "task", "run"} {
			rows, err := s.db.Query(`SELECT id, state FROM ` + table)
			must(t, err)
			for rows.Next() {
				var id int64
				var st string
				must(t, rows.Scan(&id, &st))
				if got := says[fmt.Sprint(table, id)]; got != st {
					t.Fatalf("%s %d is %q, but its events say %q", table, id, st, got)
				}
			}
			rows.Close()
		}
		// Work that was accepted is never started again.
		done := map[int64]string{}
		for _, e := range events {
			role := ""
			if e.Type == "run.started" {
				role = regexp.MustCompile(`"role":"(\w+)"`).FindStringSubmatch(string(e.Body))[1]
			}
			switch {
			case done[e.Task] == "verified" && (role != "" || e.Type == "task.verified"),
				done[e.Task] == "built" && role == "worker":
				t.Fatalf("task %d was already %s, then came event %d (%s)", e.Task, done[e.Task], e.Seq, e.Type)
			case e.Type == "handoff":
				done[e.Task] = "built"
			case e.Type == "plan", e.Type == "task.verified":
				done[e.Task] = "verified"
			case e.Type == "task.changed": // the owner wants it to be different
				done[e.Task] = ""
			case e.Type == "verdict" && strings.Contains(string(e.Body), `"pass":false`): // the only fair reason to redo it
				done[e.Task] = ""
			}
		}
	}

	for i := 0; i <= crashes; i++ {
		last := i == crashes
		// Quick agents make progress, slow ones get caught mid-step, and stuck ones would be seen if they outlived us.
		pace := []string{"2ms", "2ms", "40ms", "1h"}[rng.Intn(4)]
		if last {
			pace = "2ms"
		}
		serve := exec.Command(binary, "serve", "--sandbox=false", "--port", "0", "--pace", pace)
		serve.Env = append(os.Environ(), "PERPETUAL_HOME="+home)
		out, err := serve.StdoutPipe()
		must(t, err)
		must(t, serve.Start())
		t.Cleanup(func() { serve.Process.Kill() }) // if the test fails first
		life := time.Duration(rng.Int63n(int64(250 * time.Millisecond)))
		if last {
			life = time.Minute
		}
		crash := time.AfterFunc(life, func() { serve.Process.Kill() })
		line := make([]byte, 200)
		n, _ := io.ReadAtLeast(out, line, 10) // fails if it crashed before saying anything
		if url := regexp.MustCompile(`http://[0-9.:]+`).FindString(string(line[:n])); url != "" {
			for !confirmed {
				req, _ := http.NewRequest("POST", url+"/command", strings.NewReader(fmt.Sprintf(`{"id":"g%d","do":"goal","text":"goal %d"}`, asked, asked)))
				req.Header.Set("X-Perpetual", "1")
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					break // crashed before confirming, so ask again after the restart
				}
				res.Body.Close()
				confirmed = res.StatusCode == 200
			}
			// The owner replies while it runs, and sometimes an agent dies too.
			end, hit := time.Now().Add(life), time.Now().Add(time.Duration(rng.Int63n(int64(life)/2+1)))
			for fatal := rng.Intn(3) == 0; !last && time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
				answer(t, home, i)
				if pids := tagged(home); fatal && time.Now().After(hit) && len(pids) > 0 {
					syscall.Kill(pids[rng.Intn(len(pids))], syscall.SIGKILL)
					agents, fatal = agents+1, false
				}
			}
		}
		if last {
			for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				answer(t, home, i)
				if goals = achieved(t, home); goals == asked {
					break
				}
				if time.Now().After(end) {
					s, err := Open(home)
					must(t, err)
					defer s.Close()
					events, err := s.Events(0, 1e6)
					must(t, err)
					for _, e := range events[max(0, len(events)-12):] {
						t.Logf("%d %s %.400s", e.Seq, e.Type, e.Body)
					}
					t.Fatalf("%d of %d goals achieved", goals, asked)
				}
			}
			serve.Process.Signal(os.Interrupt)
		}
		serve.Wait()
		crash.Stop()
		for end := time.Now().Add(5 * time.Second); len(tagged(home)) > 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("an agent outlived the crash")
			}
		}
		had := len(before)
		check()
		if len(before) > had {
			busy++
		}
		answer(t, home, i)
		if !last && confirmed && strings.Count(types(before), " goal.achieved") == asked {
			asked, confirmed = asked+1, false
		}
	}
	// What was built is whole, and works.
	for goal := 1; goal <= asked; goal++ {
		out := filepath.Join(t.TempDir(), "out")
		script := `git clone -q "$1" "$2" && cd "$2" && git fsck --strict && python3 calc.py "2 * (3 - -4)"`
		raw, err := exec.Command("bash", "-c", script, "-", filepath.Join(home, "projects", fmt.Sprint(goal)+".git"), out).CombinedOutput()
		if err != nil || !strings.HasSuffix(strings.TrimSpace(string(raw)), "14") {
			t.Fatalf("goal %d: %v %s", goal, err, raw)
		}
	}
	for _, dir := range []string{"packs", "scratch"} {
		if left, _ := os.ReadDir(filepath.Join(home, dir)); len(left) > 0 {
			t.Errorf("%d things left in %s", len(left), dir)
		}
	}
	history := types(before)
	if n := strings.Count(history, " goal.added"); n != asked {
		t.Fatalf("%d goals from %d requests", n, asked)
	}
	for _, e := range before {
		if strings.Contains(string(e.Body), `"state":"lost"`) {
			lost++
		}
	}
	cut.Add(int64(lost))
	killed.Add(int64(agents))
	t.Logf("%d crashes, %d with new work on record, %d runs cut off and redone, %d agents ended, %d of %d goals achieved",
		crashes, busy, lost, agents, goals, asked)
}

// answer does what the owner does. It unblocks tasks whose agents we ended three times. It asks for a change to every
// plan before it accepts one, and for another while that one is being built.
func answer(t *testing.T, home string, round int) {
	t.Helper()
	s, err := Open(home)
	must(t, err)
	defer s.Close()
	rows, err := s.db.Query(`SELECT id FROM task WHERE state = 'blocked'`)
	must(t, err)
	var blocked []int64
	for rows.Next() {
		var id int64
		must(t, rows.Scan(&id))
		blocked = append(blocked, id)
	}
	rows.Close()
	for _, id := range blocked {
		must(t, s.Answer(Request{"t", fmt.Sprint(round, "-", id)}, id, "carry on"))
	}
	rows, err = s.db.Query(`SELECT id, offer, (SELECT count(*) FROM event WHERE goal = g.id AND type = 'revise' AND actor = 'human'),
	                        EXISTS (SELECT 1 FROM task WHERE goal = g.id AND kind = 'work') FROM goal g WHERE state = 'active'`)
	must(t, err)
	type goal struct {
		id       int64
		offer    string
		said     int
		building bool
	}
	var goals []goal
	for rows.Next() {
		var g goal
		must(t, rows.Scan(&g.id, &g.offer, &g.said, &g.building))
		goals = append(goals, g)
	}
	rows.Close()
	for _, g := range goals {
		req, err := Request{"owner", fmt.Sprint(g)}, error(nil)
		switch {
		case g.said == 0 && g.offer != "":
			err = s.Revise(req, g.id, "Leave out bad input")
		case g.offer != "":
			err = s.AcceptPlan(req, g.id, g.offer)
		case g.said == 1 && g.building:
			err = s.Revise(req, g.id, "Bring back bad input")
		}
		if err != nil && !errors.Is(err, ErrGone) { // the harness can be faster
			t.Fatal(err)
		}
	}
}

func achieved(t *testing.T, home string) int {
	t.Helper()
	s, err := Open(home)
	must(t, err)
	defer s.Close()
	events, err := s.Events(0, 1e6)
	must(t, err)
	return strings.Count(types(events), " goal.achieved")
}

func types(events []Event) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString(" " + e.Type)
	}
	return b.String()
}

// tagged finds the processes of agents that belong to a harness.
func tagged(home string) (pids []int) {
	files, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, f := range files {
		if env, _ := os.ReadFile(f); bytes.Contains(env, []byte("PERPETUAL_RUN="+home+"#")) {
			pid, _ := strconv.Atoi(strings.Split(f, "/")[2])
			pids = append(pids, pid)
		}
	}
	return pids
}

package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/fetch"
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/store"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "perpetual")
	if err == nil {
		binary = filepath.Join(dir, "perpetual")
		var out []byte
		if out, err = exec.Command("go", "build", "-o", binary, "../../cmd/perpetual").CombinedOutput(); err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// lately is what the last harness under test recorded, to explain a failure.
var lately func() string

func eventually(t *testing.T, what string, ok func() bool) time.Duration {
	t.Helper()
	began := time.Now()
	for !ok() {
		if time.Since(began) > time.Minute {
			if lately != nil {
				t.Log(lately())
			}
			t.Fatal("never happened: ", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return time.Since(began)
}

func open(t *testing.T, home string) *store.Store {
	t.Helper()
	s, err := store.Open(home)
	must(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func count(t *testing.T, s *store.Store, kind string) (n int) {
	t.Helper()
	events, err := s.Events(0, 1e6)
	must(t, err)
	for _, e := range events {
		if e.Type == kind {
			n++
		}
	}
	return n
}

// start runs a controller in this process with the given team.
func start(t *testing.T, s *store.Store, team []controller.Agent, change func(*controller.Controller)) {
	lately = func() (out string) {
		events, _ := s.Events(0, 1e6)
		for _, e := range events[max(0, len(events)-6):] {
			out += fmt.Sprintf("%d %s %.400s\n", e.Seq, e.Type, e.Body)
		}
		return out
	}
	c := &controller.Controller{Store: s, Projects: project.Open(s.Home), Team: team, Env: []string{"PERPETUAL_PACE=1ms", "PATH=/usr/bin:/bin"},
		Lease: 5 * time.Second, MaxRun: time.Minute, Tick: 10 * time.Millisecond}
	if change != nil {
		change(c)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
}

func fakes() (team []controller.Agent) {
	for _, a := range [][2]string{{"planner", "planner"}, {"worker-1", "worker"}, {"worker-2", "worker"}, {"verifier", "verifier"}} {
		script := "fake-agent"
		if a[1] == "verifier" {
			script = "check-agent"
		}
		team = append(team, controller.Agent{Name: a[0], Role: a[1], Command: []string{binary, script}})
	}
	return team
}

func TestAStuckAgentWaitsForTheOwnerWhileOthersCarryOn(t *testing.T) {
	s := open(t, t.TempDir())
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "one (get stuck)"))
	must(t, s.AddGoal(store.Request{Source: "t", ID: "2"}, "two"))
	start(t, s, fakes(), nil)
	eventually(t, "the other goal is achieved", func() bool { return count(t, s, "goal.achieved") == 1 && count(t, s, "stuck") == 1 })
	events, _ := s.Events(0, 1000)
	for _, e := range events {
		if e.Type == "stuck" {
			must(t, s.Answer(store.Request{Source: "t", ID: "a"}, e.Task, "yes"))
		}
	}
	eventually(t, "both goals achieved", func() bool { return count(t, s, "goal.achieved") == 2 })
}

// A check can fail through no fault of the work. The next worker then finds nothing to change.
func TestRightWorkThatWasRejectedIsCheckedAgain(t *testing.T) {
	s := open(t, t.TempDir())
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "one"))
	team := fakes()
	once := filepath.Join(t.TempDir(), "once")
	team[3].Command = []string{"/bin/bash", "-c", `read -r brief
		if [ ! -e "$1" ]; then touch "$1"; echo '{"type":"verdict","pass":false,"checks":[{"name":"x","ok":false}]}'; exit; fi
		"$0" check-agent <<<"$brief"`, binary, once}
	start(t, s, team, nil)
	eventually(t, "the goal is achieved", func() bool { return count(t, s, "goal.achieved") == 1 })
	if n := count(t, s, "task.returned"); n != 2 { // the wrong rejection, and the scripted one
		t.Errorf("%d rejections", n)
	}
}

// site stands in for the web. It serves a page with one link, and keeps what it was asked for.
type site struct {
	mu    sync.Mutex
	asked []string
	wait  chan struct{} // if set, it answers only when the run is stopped
}

func (w *site) Get(ctx context.Context, sites string, urls []string) (out []fetch.Page) {
	w.mu.Lock()
	w.asked = append(w.asked, urls...)
	w.mu.Unlock()
	if w.wait != nil {
		<-ctx.Done()
		close(w.wait)
	}
	for _, u := range urls {
		out = append(out, fetch.Page{URL: u, File: fetch.Folder + "/page.html", Bytes: 1, Body: []byte(`<a href="/next">` + u)})
	}
	return out
}

func TestAPlannerGetsWebPagesBeforeItPlans(t *testing.T) {
	s, web := open(t, t.TempDir()), &site{}
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "one", "example.com"))
	must(t, s.AddGoal(store.Request{Source: "t", ID: "2"}, "two"))
	start(t, s, fakes(), func(c *controller.Controller) { c.Web = web })
	eventually(t, "both goals achieved", func() bool { return count(t, s, "goal.achieved") == 2 })
	if !slices.Equal(web.asked, []string{"https://example.com/"}) {
		t.Errorf("asked for %v", web.asked)
	}
	heads, err := s.Heads()
	must(t, err)
	p := project.Open(s.Home)
	files, err := p.Files(1, heads[1])
	must(t, err)
	if !slices.Equal(files, []string{"calc.py", "research/page.html", "research/pages.json"}) {
		t.Errorf("the project holds %v", files)
	}
}

// I11: what a planner has read could tell it to send something out in an address.
func TestAfterReadingAPageOnlyLinksCanBeFollowed(t *testing.T) {
	s, web := open(t, t.TempDir()), &site{}
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "see https://goal.com/doc.", "*"))
	start(t, s, shell(`read -r brief
		case "$brief" in
		*'"looked":3'*) sleep 60;;
		*'"looked":'*) echo '{"type":"look","urls":["https://a.com/next","https://goal.com/doc","https://evil.com/?stolen=1","https://a.com/next?x=1"]}';;
		*) echo '{"type":"look","urls":["https://a.com/first"]}';;
		esac`), func(c *controller.Controller) { c.Web = web })
	eventually(t, "it has looked three times", func() bool { return count(t, s, "pages.saved") == 3 })
	web.mu.Lock()
	defer web.mu.Unlock()
	next := []string{"https://a.com/next", "https://goal.com/doc"}
	if want := append(append([]string{"https://a.com/first"}, next...), next...); !slices.Equal(web.asked, want) {
		t.Errorf("asked for %v", web.asked)
	}
	pages, err := s.Pages(1)
	must(t, err)
	names := map[string]int{}
	for _, p := range pages {
		names[p.File]++
	}
	if len(pages) != 9 || names[""] != 4 {
		t.Errorf("%d pages, %v", len(pages), names)
	}
	delete(names, "")
	for f, n := range names {
		if n > 1 {
			t.Errorf("%s was replaced", f)
		}
	}
}

func TestLookingHasLimits(t *testing.T) {
	for why, c := range map[string]struct{ sites, script string }{
		"no web":   {"", `echo '{"type":"look","urls":["https://a.com/"]}'`},
		"no pages": {"*", `echo '{"type":"look","urls":[]}'`},
		"many":     {"*", `echo '{"type":"look","urls":["1","2","3","4","5","6","7","8","9","10","11"]}'`},
	} {
		t.Run(why, func(t *testing.T) {
			s, web := open(t, t.TempDir()), &site{}
			must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g", c.sites))
			start(t, s, shell("read -r b; "+c.script), func(c *controller.Controller) { c.Web = web })
			eventually(t, "the owner is asked", func() bool { return count(t, s, "task.blocked") == 1 })
			if web.mu.Lock(); len(web.asked) > 0 {
				t.Errorf("asked for %v", web.asked)
			}
			web.mu.Unlock()
		})
	}
}

// I6: stopping also ends what the harness does on an agent's behalf.
func TestI6AKillEndsADownload(t *testing.T) {
	s, web := open(t, t.TempDir()), &site{wait: make(chan struct{})}
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g", "*"))
	start(t, s, shell(`read -r b; echo '{"type":"look","urls":["https://a.com/"]}'; sleep 60`), func(c *controller.Controller) { c.Web = web })
	eventually(t, "it is downloading", func() bool { return count(t, s, "look") == 1 })
	must(t, s.Kill(store.Request{Source: "t", ID: "k"}, 0))
	select {
	case <-web.wait:
	case <-time.After(5 * time.Second):
		t.Fatal("the download carries on")
	}
	if count(t, s, "pages.saved") != 0 {
		t.Error("its pages were saved")
	}
}

func shell(script string) []controller.Agent {
	return []controller.Agent{{Name: "planner", Role: "planner", Command: []string{"/bin/sh", "-c", script}}}
}

// agentPid is the process of the only running agent, or 0.
func agentPid(t *testing.T, s *store.Store) int {
	t.Helper()
	snap, err := s.Snapshot()
	must(t, err)
	for _, r := range snap["runs"] {
		if r["state"] == "running" {
			return int(r["pid"].(int64))
		}
	}
	return 0
}

func groupAlive(pid int) bool { return syscall.Kill(-pid, 0) == nil }

func TestTheTeamFinishesTwoGoals(t *testing.T) {
	s := open(t, t.TempDir())
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "one"))
	must(t, s.AddGoal(store.Request{Source: "t", ID: "2"}, "two"))
	start(t, s, fakes(), nil)
	eventually(t, "both goals achieved", func() bool { return count(t, s, "goal.achieved") == 2 })
	if n := count(t, s, "task.returned"); n != 2 {
		t.Fatalf("%d rejections, want one per goal", n)
	}
}

// I6: every process in scope ends within 5 seconds, even one that ignores requests to stop.
func TestI6StubbornAgentsAndTheirChildrenEnd(t *testing.T) {
	s := open(t, t.TempDir())
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
	start(t, s, shell(`trap "" TERM INT HUP; sleep 60 & while :; do sleep 1; done`), nil)
	var pid int
	eventually(t, "the agent started", func() bool {
		pid = agentPid(t, s)
		return pid != 0
	})
	must(t, s.Kill(store.Request{Source: "t", ID: "k"}, 0))
	if took := eventually(t, "the whole group ended", func() bool { return !groupAlive(pid) }); took > 5*time.Second {
		t.Fatal(took)
	}
}

// I6: `perpetual kill` works when the harness is frozen solid.
func TestI6KillWorksWhenTheHarnessIsStuck(t *testing.T) {
	home := t.TempDir()
	env := append(os.Environ(), "PERPETUAL_HOME="+home)
	serve := exec.Command(binary, "serve", "--sandbox=false", "--port", "0", "--pace", "30s")
	serve.Env = env
	must(t, serve.Start())
	defer func() { serve.Process.Kill(); serve.Wait() }()
	s := open(t, home)
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
	var pid int
	eventually(t, "the agent started", func() bool {
		if count(t, s, "progress") > 0 {
			pid = agentPid(t, s)
		}
		return pid != 0
	})
	must(t, serve.Process.Signal(syscall.SIGSTOP))
	began := time.Now()
	kill := exec.Command(binary, "kill")
	kill.Env = env
	if out, err := kill.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	// Its parent is frozen and cannot collect it, so "ended" means it is gone or a zombie.
	eventually(t, "the agent ended", func() bool {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		return err != nil || strings.Contains(string(raw), ") Z ")
	})
	if took := time.Since(began); took > 5*time.Second {
		t.Fatal(took)
	}
	must(t, serve.Process.Signal(syscall.SIGCONT))
}

func TestAgentsThatMisbehaveFailTheirRun(t *testing.T) {
	for name, c := range map[string]struct{ script, why string }{
		"silent exit":   {`read b`, "without a result"},
		"not a report":  {`read b; echo hello`, "not a report"},
		"wrong role":    {`read b; echo '{"type":"verdict","pass":true}'`, "cannot send"},
		"crash":         {`read b; echo "no disk" >&2; exit 3`, "no disk"},
		"takes forever": {`read b; sleep 60`, "the time for one try is up"},
		"no such thing": {``, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t, t.TempDir())
			must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
			team := shell(c.script)
			if c.script == "" {
				team[0].Command, c.why = []string{"/no/such/program"}, "could not start"
			}
			start(t, s, team, func(c *controller.Controller) { c.MaxRun = 300 * time.Millisecond })
			eventually(t, "a person is asked", func() bool { return count(t, s, "task.blocked") == 1 })
			events, _ := s.Events(0, 1000)
			if last := string(events[len(events)-1].Body); !strings.Contains(last, c.why) {
				t.Fatalf("%q does not explain %q", last, c.why)
			}
		})
	}
}

func TestAgentsInheritNothing(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "canary")
	s := open(t, t.TempDir())
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
	start(t, s, shell(`read b; env | grep ANTHROPIC >&2; exit 1`), nil)
	eventually(t, "it failed", func() bool { return count(t, s, "task.blocked") == 1 })
	events, _ := s.Events(0, 1000)
	for _, e := range events {
		if strings.Contains(string(e.Body), "canary") {
			t.Fatal("an agent saw our environment")
		}
	}
}

func TestRestartPutsTheTaskBack(t *testing.T) {
	home := t.TempDir()
	env := append(os.Environ(), "PERPETUAL_HOME="+home)
	serve := exec.Command(binary, "serve", "--sandbox=false", "--port", "0", "--pace", "30s")
	serve.Env = env
	must(t, serve.Start())
	s := open(t, home)
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
	eventually(t, "work started", func() bool { return count(t, s, "progress") > 0 })
	pid := agentPid(t, s)
	must(t, serve.Process.Kill())
	serve.Wait()
	eventually(t, "the agent died with the harness", func() bool { return !groupAlive(pid) })
	start(t, s, fakes(), nil)
	eventually(t, "the goal is achieved", func() bool { return count(t, s, "goal.achieved") == 1 })
}

// The owner changes the plan while two agents are at work. Only the one whose step is dropped ends.
func TestChangingThePlanEndsTheAgentsItConcerns(t *testing.T) {
	s, n := open(t, t.TempDir()), 0
	req := func() store.Request { n++; return store.Request{Source: "t", ID: fmt.Sprint(n)} }
	step := func(key string) store.Draft {
		return store.Draft{Key: key, Title: key, Proof: "p", Checks: []store.Command{{Name: "c", Run: "true"}}}
	}
	decide := func(r store.Report) { // as the planner and then the owner
		g, err := s.Next("planner", "planner", time.Minute)
		if err != nil || g == nil {
			t.Fatal(g, err)
		}
		_, err = s.Accept(g.Run, g.Fence, r)
		must(t, err)
		events, err := s.Events(0, 1000)
		must(t, err)
		for _, e := range slices.Backward(events) {
			if e.Type == "plan" {
				must(t, s.AcceptPlan(req(), 1, e.ID))
				return
			}
		}
	}
	must(t, s.DiscussGoal(req(), "g"))
	decide(store.Report{Type: "plan", Tasks: []store.Draft{step("a"), step("b")}})
	pids := filepath.Join(t.TempDir(), "pids")
	team := []controller.Agent{}
	for _, name := range []string{"worker-1", "worker-2"} {
		team = append(team, controller.Agent{Name: name, Role: "worker", Command: []string{"/bin/bash", "-c", `read -r brief
			[[ $brief =~ \"task\":\"([a-c])\" ]]; echo "${BASH_REMATCH[1]} $$" >>"$0"; setsid sleep 60 & wait`, pids}})
	}
	start(t, s, team, nil)
	alive := func(task string) bool {
		raw, _ := os.ReadFile(pids)
		_, rest, ok := strings.Cut("\n"+string(raw), "\n"+task+" ")
		pid, _ := strconv.Atoi(strings.SplitN(rest, "\n", 2)[0])
		return ok && groupAlive(pid)
	}
	eventually(t, "both work", func() bool { return alive("a") && alive("b") })
	must(t, s.Revise(req(), 1, "c instead of b"))
	decide(store.Report{Type: "plan", Drop: []string{"step-3"}, Tasks: []store.Draft{step("c")}})
	took := eventually(t, "the agent on b ends, and one starts on c", func() bool { return !alive("b") && alive("c") })
	if !alive("a") || took > 5*time.Second {
		t.Fatal("the other agent was ended as well, or it took too long: ", took)
	}
}

// What an agent started must not outlive the harness's crash, nor a kill, even if it left the agent's process group.
func TestLeftoversOfAnAgentAreEnded(t *testing.T) {
	for _, how := range []string{"crash", "kill"} {
		t.Run(how, func(t *testing.T) {
			home := t.TempDir()
			s := open(t, home)
			must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
			pids := filepath.Join(home, "pids")
			helper := exec.Command(os.Args[0], "-test.run=TestHelperHarness")
			helper.Env = append(os.Environ(), "HELPER_HOME="+home, "HELPER_SCRIPT=read b; sleep 60 & echo $! >>"+pids+"; setsid sleep 60 & echo $! >>"+pids+"; wait")
			must(t, helper.Start())
			defer func() { helper.Process.Kill(); helper.Wait() }()
			var left []string
			eventually(t, "both children started", func() bool {
				raw, _ := os.ReadFile(pids)
				left = strings.Fields(string(raw))
				return len(left) == 2
			})
			if how == "crash" {
				must(t, helper.Process.Kill())
				helper.Wait()
				start(t, s, nil, nil)
			} else {
				must(t, s.Kill(store.Request{Source: "t", ID: "k"}, 0))
				must(t, controller.EndCancelled(s))
			}
			took := eventually(t, "the children ended", func() bool {
				for _, pid := range left {
					if raw, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil && !strings.Contains(string(raw), ") Z ") {
						return false
					}
				}
				return true
			})
			if took > 5*time.Second {
				t.Fatal(took)
			}
		})
	}
}

// TestHelperHarness is not a test: it is a harness in its own process, for the test above to crash.
func TestHelperHarness(t *testing.T) {
	if home := os.Getenv("HELPER_HOME"); home != "" {
		start(t, open(t, home), shell(os.Getenv("HELPER_SCRIPT")), nil)
		time.Sleep(time.Minute)
	}
}

func TestThePageTakesCommandsOnlyFromItself(t *testing.T) {
	home := t.TempDir()
	serve := exec.Command(binary, "serve", "--sandbox=false", "--port", "0", "--pace", "1ms")
	serve.Env = append(os.Environ(), "PERPETUAL_HOME="+home)
	out, err := serve.StdoutPipe()
	must(t, err)
	must(t, serve.Start())
	defer func() { serve.Process.Signal(os.Interrupt); serve.Wait() }()
	buf := make([]byte, 200)
	n, err := out.Read(buf)
	must(t, err)
	url := regexp.MustCompile(`http://[0-9.:]+`).FindString(string(buf[:n]))

	send := func(body string, headers map[string]string) int {
		req, _ := http.NewRequest("POST", url+"/command", strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if h := headers["Host"]; h != "" {
			req.Host = h
		}
		res, err := http.DefaultClient.Do(req)
		must(t, err)
		res.Body.Close()
		return res.StatusCode
	}
	ours := map[string]string{"X-Perpetual": "1"}
	goal := `{"id":"1","do":"goal","text":"g"}`
	if got := send(goal, nil); got != 403 {
		t.Error("another site could start a goal:", got)
	}
	if got := send(goal, map[string]string{"X-Perpetual": "1", "Host": "evil.example"}); got != 403 {
		t.Error("a rebound name could start a goal:", got)
	}
	for range 2 { // the second is a repeat
		if got := send(goal, ours); got != 200 {
			t.Fatal(got)
		}
	}
	s := open(t, home)
	latest := func(n int) (id string) { // the n-th plan
		eventually(t, "a plan", func() bool { return count(t, s, "plan") == n })
		events, _ := s.Events(0, 1000)
		for _, e := range events {
			if e.Type == "plan" {
				id = e.ID
			}
		}
		return id
	}
	first := latest(1)
	if got := send(`{"id":"2","do":"revise","goal":1,"text":"leave out brackets"}`, ours); got != 200 {
		t.Fatal(got)
	}
	second := latest(2)
	if got := send(`{"id":"3","do":"accept","goal":1,"plan":"`+first+`"}`, ours); got == 200 {
		t.Error("a plan that was replaced could be accepted")
	}
	if got := send(`{"id":"4","do":"accept","goal":1,"plan":"`+second+`"}`, nil); got != 403 {
		t.Error("another site could accept a plan:", got)
	}
	if got := send(`{"id":"5","do":"accept","goal":1,"plan":"`+second+`"}`, ours); got != 200 {
		t.Fatal(got)
	}
	eventually(t, "the goal is achieved", func() bool { return count(t, s, "goal.achieved") == 1 })
	if n := count(t, s, "goal.added"); n != 1 {
		t.Fatalf("%d goals from one request sent twice", n)
	}
	res, err := http.Get(url + "/state")
	must(t, err)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !json.Valid(raw) || !strings.Contains(string(raw), `"inbox"`) {
		t.Fatal(string(raw))
	}
}

// The second worker changes nothing. It can only succeed if it has the files of the first.
func TestTheNextWorkerCarriesOnFromTheFilesOfOneThatDied(t *testing.T) {
	s := open(t, t.TempDir())
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "one"))
	team := fakes()
	once := filepath.Join(t.TempDir(), "once")
	for i := 1; i <= 2; i++ {
		team[i].Command = []string{"/bin/bash", "-c", `read -r brief
			if [[ $brief == *'"resume"'* ]]; then echo '{"type":"handoff","changed":"nothing more"}'; exit; fi
			if [ ! -e "$1" ]; then touch "$1"; "$0" fake-agent <<<"$brief" | sed -u '/"type":"saved"/q'; exit; fi
			"$0" fake-agent <<<"$brief"`, binary, once}
	}
	start(t, s, team, nil)
	eventually(t, "the goal is achieved", func() bool { return count(t, s, "goal.achieved") == 1 })
	events, _ := s.Events(0, 1000)
	var resumed []string
	for _, e := range events {
		var b struct{ Brief store.Brief }
		json.Unmarshal(e.Body, &b)
		if e.Type == "run.started" && b.Brief.Role == "worker" && len(b.Brief.Resume) > 0 {
			resumed = append(resumed, b.Brief.Resume...)
		}
	}
	if len(resumed) < 2 || !strings.Contains(strings.Join(resumed, "\n"), "Making * and / go before + and -") {
		t.Errorf("the next worker was told %q", resumed)
	}
}

// A plan can be right but for one detail. The next try gets the reason and the plan, and need not start over.
func TestARefusedPlanGoesBackWithTheReason(t *testing.T) {
	s := open(t, t.TempDir())
	must(t, s.DiscussGoal(store.Request{Source: "t", ID: "1"}, "g"))
	const task = `{"key":"a","title":"A","proof":"p","checks":[{"name":"c","run":"true"}]}`
	start(t, s, []controller.Agent{{Name: "planner", Role: "planner", Command: []string{"/bin/bash", "-c", `read -r brief
		if [[ $brief == *"there is no step"*"to drop"*"worth keeping"* ]]; then echo '{"type":"plan","text":"repaired","tasks":[` + task + `]}'
		else echo '{"type":"plan","text":"worth keeping","tasks":[` + task + `],"drop":["step-99"]}'; fi; sleep 5`}}}, nil)
	eventually(t, "the repaired plan arrives", func() bool {
		events, err := s.Events(0, 1000)
		must(t, err)
		return slices.ContainsFunc(events, func(e store.Event) bool { return e.Type == "plan" && strings.Contains(string(e.Body), "repaired") })
	})
}

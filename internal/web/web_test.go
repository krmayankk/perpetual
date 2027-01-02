package web

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/krmayankk/perpetual/docs/architecture"
	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/fetch"
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/store"
)

const hostile = `<img src=x onerror=alert(1)>`

// history makes one goal that contains every type of event.
func history(t *testing.T) *store.Store {
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	n := 0
	req := func() store.Request { n++; return store.Request{Source: "t", ID: fmt.Sprint(n)} }
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	next := func(role string) *store.Grant {
		t.Helper()
		g, err := s.Next(role, role, time.Minute)
		if err != nil || g == nil {
			t.Fatal(role, g, err)
		}
		return g
	}
	report := func(g *store.Grant, r store.Report) {
		t.Helper()
		_, err := s.Accept(g.Run, g.Fence, r)
		do(err)
	}
	do(s.Kill(req(), 0))
	do(s.Release(req()))
	do(s.SetBudget(req(), 5e6))
	do(s.DiscussGoal(req(), hostile, "*"))
	do(s.AddNote(req(), 1, 0, "a note"))
	p := project.Open(s.Home)
	head, err := p.Start(1)
	do(err)
	commit, err := p.Apply(1, head, []byte("diff --git a/<b>x b/<b>x\nnew file mode 100644\n--- /dev/null\n+++ b/<b>x\n@@ -0,0 +1 @@\n+"+hostile+"\n"), "x")
	do(err)
	g := next("planner")
	report(g, store.Report{Type: "look", Text: hostile, URLs: []string{"https://" + hostile}})
	do(s.AddNote(req(), 1, 0, hostile))
	notes, err := s.Notes(1, g.Task, g.Noted)
	do(err)
	report(g, store.Report{Type: "heard", Note: notes[0].ID, Text: hostile})
	do(s.Saved(g, commit, []fetch.Page{{URL: hostile, File: "<b>x", Bytes: 5}, {URL: hostile, Why: hostile}}))
	g = next("planner")
	report(g, store.Report{Type: "progress", Text: hostile})
	report(g, store.Report{Type: "progress", Text: "Running: " + hostile, Call: "1", Command: hostile})
	report(g, store.Report{Type: "output", Call: "1", Text: hostile, Failed: true})
	report(g, store.Report{Type: "plan", About: &store.About{Name: hostile, What: hostile, Helps: hostile, Story: "s", Try: "t"}, Tasks: []store.Draft{{Key: "a", Title: "A", Plain: hostile, Proof: "p", Checks: []store.Command{{Name: "n", Run: "true"}}}, {Key: "b", Title: hostile, Proof: "p", Checks: []store.Command{{Name: "n", Run: "true"}}, After: []string{"a"}}}})
	newest := func() (id string) {
		events, err := s.Events(0, 1000)
		do(err)
		for _, e := range events {
			if e.Type == "plan" {
				id = e.ID
			}
		}
		return id
	}
	do(s.AcceptPlan(req(), 1, newest()))
	g = next("worker")
	do(s.Fail(g.Run, "lost", "quiet"))
	do(s.Refused(g.Run, store.Report{Type: "handoff"}))
	report(next("worker"), store.Report{Type: "stuck", Text: hostile, Need: "n"})
	do(s.Answer(req(), 2, hostile))
	report(next("worker"), store.Report{Type: "handoff", Work: commit, Changed: "x", Risk: "y"})
	report(next("verifier"), store.Report{Type: "verdict", Checks: []store.Check{{Name: "c", Output: hostile}}})
	report(next("worker"), store.Report{Type: "handoff", Work: commit})
	report(next("verifier"), store.Report{Type: "verdict", Pass: true, Work: commit, Checks: []store.Check{{Name: "c", OK: true}}})
	for range 3 {
		do(s.Fail(next("worker").Run, "failed", "crashed"))
	}
	changed, added := store.Draft{Key: "step-3", Title: hostile, Proof: hostile, Checks: []store.Command{{Name: hostile, Run: "true"}}}, store.Draft{Key: "c", Title: "C", Proof: "p", Checks: []store.Command{{Name: "n", Run: "true"}}}
	do(s.Revise(req(), 1, hostile))
	report(next("planner"), store.Report{Type: "plan", Text: hostile, Tasks: []store.Draft{changed}})
	do(s.DeclinePlan(req(), 1, newest()))
	do(s.Revise(req(), 1, "why?"))
	report(next("planner"), store.Report{Type: "plan", Text: "because " + hostile})
	do(s.Revise(req(), 1, "again"))
	changed.After = []string{"step-2"}
	report(next("planner"), store.Report{Type: "plan", Text: hostile, Tasks: []store.Draft{changed, added}, Asks: []store.Choice{{Question: hostile, Recommend: hostile}}})
	do(s.AcceptPlan(req(), 1, newest()))
	do(s.Revise(req(), 1, "without c"))
	report(next("planner"), store.Report{Type: "plan", Text: hostile, Drop: []string{"step-7"}})
	do(s.AcceptPlan(req(), 1, newest()))
	do(s.Ask(req(), 1, hostile))
	report(next("guide"), store.Report{Type: "reply", Text: "**bold " + hostile + "** and `code " + hostile + "`\n\n- one " + hostile + "\n\n```\n$ run " + hostile + "\n```\nThe end * of `it"})
	do(s.Ask(req(), 1, "never answered"))
	do(s.Kill(req(), 1))
	do(s.Published(1, store.Publication{Repo: hostile, Head: "x", Pushed: "x"}, false))
	do(s.Published(1, store.Publication{Repo: hostile, Head: "x", Pushed: "x"}, true))
	return s
}

func TestTheArchitecturePageDrawsEveryPicture(t *testing.T) {
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("no browser here to look at the page")
	}
	figures := strings.Count(string(architecture.Page), "<figure id=")
	raw, err := exec.Command(chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--user-data-dir="+t.TempDir(),
		"--virtual-time-budget=1000", "--dump-dom", "file://"+file(t, architecture.Page)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if drawn := strings.Count(string(raw), `role="img"`); figures == 0 || drawn != figures {
		t.Fatalf("%d of %d pictures drawn", drawn, figures)
	}
	if n := strings.Count(string(raw), `href="#`); n != strings.Count(string(architecture.Page), "<section id=") {
		t.Fatalf("%d links in the contents", n)
	}
}

func file(t *testing.T, content []byte) string {
	path := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The rule: anything the harness knows can be seen on the page, and agents cannot put HTML there.
func TestEveryEventCanBeSeenOnThePage(t *testing.T) {
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		t.Skip("no browser here to look at the page")
	}
	s := history(t)
	events, _ := s.Events(0, 1000)
	server := httptest.NewUnstartedServer(nil)
	real := Handler(s, []controller.Agent{{Name: "planner", Role: "planner"}, {Name: "worker", Role: "worker"}, {Name: "guide", Role: "guide"}, {Name: "verifier", Role: "verifier"}},
		server.Listener.Addr().(*net.TCPAddr).Port)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The browser waits for requests to finish, so end the stream after the history.
		ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
		defer cancel()
		real.ServeHTTP(w, r.WithContext(ctx))
	})
	server.Start()
	t.Cleanup(server.Close) // after the parallel subtests, unlike defer
	for _, tab := range []string{"record", "conversation", "team", "state", "record/event/2", "team/task/2", "team/run/1", "team/run/2", "team/agent/verifier", "files", "plan", "chat", "terminal"} {
		t.Run(tab, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			raw, err := exec.CommandContext(ctx, chrome, "--headless=new", "--no-sandbox", "--disable-gpu",
				"--user-data-dir="+t.TempDir(), "--virtual-time-budget=2000", "--dump-dom", server.URL+"/#"+tab).Output()
			if err != nil {
				t.Fatal(err)
			}
			dom := string(raw)
			if strings.Contains(dom, "<img") {
				t.Error("an agent's text was treated as HTML")
			}
			switch tab {
			case "record", "conversation":
				for _, e := range events {
					if !strings.Contains(dom, fmt.Sprintf(`data-seq="%d"`, e.Seq)) {
						t.Errorf("event %d (%s) is missing", e.Seq, e.Type)
					}
					if tab == "conversation" && strings.Contains(dom, ">"+e.Type+"<") {
						t.Errorf("%s has no plain words", e.Type)
					}
				}
			case "team":
				if !strings.Contains(dom, `class="job bad"`) || !strings.Contains(dom, "Stopped") {
					t.Error("the team or its tasks are missing")
				}
			case "team/run/2":
				if !strings.Contains(dom, `<pre class="ran">$ &lt;img`) || !strings.Contains(dom, `<pre class="out bad">&lt;img`) {
					t.Error("the command or its output is missing")
				}
			case "record/event/2", "team/task/2", "team/run/1", "team/agent/verifier":
				_, drawer, _ := strings.Cut(dom, `id="drawer"`)
				drawer, _, _ = strings.Cut(drawer, "<script>")
				want := map[string]string{"record/event/2": "As stored", "team/task/2": "What happened", "team/run/1": "What it was told",
					"team/agent/verifier": "Other runs"}[tab]
				if !strings.Contains(drawer, "<h2 class=\"\">"+want+"</h2>") || strings.Contains(drawer, "undefined") {
					t.Error("the details are missing or incomplete")
				}
			case "plan":
				if strings.Count(dom, `class="stage"`) != 2 {
					t.Error("two steps that wait for each other are not two stages")
				}
				if !strings.Contains(dom, "How it helps you") || !strings.Contains(dom, "Steps, 1 of 2 done") || !strings.Contains(dom, "How the plan changed") {
					t.Error("the plan is missing")
				}
			case "chat":
				for _, want := range []string{"<b class=\"\">bold &lt;img", "<code class=\"\">code &lt;img", "$ run &lt;img", ">Copy</button>", "The end * of `it", "Stopped", "To everyone working: ", "To the planner: ", ">You kept the plan as it was<", ">✓ You accepted this<", ">left out<", ">different<", ">new<", "The other step stays as it is"} {
					if !strings.Contains(dom, want) {
						t.Errorf("%q is missing", want)
					}
				}
			case "files":
				if !strings.Contains(dom, "&lt;img src=x onerror=alert(1)&gt;") || !strings.Contains(dom, "&lt;b&gt;x") {
					t.Error("the file is missing")
				}
			case "state":
				if !strings.Contains(dom, "Tasks and leases") {
					t.Error("the tables are missing")
				}
			}
		})
	}
}

// A terminal is the most powerful thing on the page, so nobody else may open one or read it.
func TestOtherWebsitesCannotUseTheTerminal(t *testing.T) {
	h := Handler(history(t), nil, 8421)
	try := func(method, host string, header map[string]string) (int, string) {
		r := httptest.NewRequest(method, "http://"+host+"/terminal?goal=1", strings.NewReader(`{"goal":1,"do":"open","cols":80,"rows":24}`))
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Access-Control-Allow-Headers") != "" {
			t.Error("another website is allowed to read the answer")
		}
		return w.Code, w.Body.String()
	}
	ours := map[string]string{"X-Perpetual": "1"}
	if code, _ := try("POST", "127.0.0.1:8421", map[string]string{"Origin": "https://evil.example", "Content-Type": "text/plain"}); code != 403 {
		t.Errorf("a form of another website got %d", code)
	}
	if code, _ := try("OPTIONS", "127.0.0.1:8421", map[string]string{"Origin": "https://evil.example", "Access-Control-Request-Headers": "x-perpetual"}); code != 403 {
		t.Errorf("asking first got %d", code)
	}
	for _, method := range []string{"GET", "POST"} { // a name of theirs that points to this computer
		if code, _ := try(method, "evil.example:8421", ours); code != 403 {
			t.Errorf("%s through another name got %d", method, code)
		}
	}
	if code, body := try("POST", "127.0.0.1:8421", ours); code != 400 || !strings.Contains(body, "sandbox") {
		t.Errorf("without a sandbox: %d %s", code, body)
	}
}

// A tab that was hidden asks for what it missed, and the browser's own count wins when it lost contact.
func TestAStreamCarriesOnWhereThePageWas(t *testing.T) {
	h := Handler(history(t), nil, 8421)
	first := func(url, header string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:8421"+url, nil)
		if header != "" {
			r.Header.Set("Last-Event-ID", header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		_, rest, _ := strings.Cut(w.Body.String(), "\nid: ")
		id, _, _ := strings.Cut(rest, "\n")
		return id
	}
	for _, c := range [][3]string{{"/events", "", "1"}, {"/events?after=0", "", "1"}, {"/events?after=3", "", "4"}, {"/events?after=3", "5", "6"}} {
		if got := first(c[0], c[1]); got != c[2] {
			t.Errorf("%s with %q starts at %q, not %s", c[0], c[1], got, c[2])
		}
	}
}

// What an agent is writing right now reaches the page, but not the record.
func TestThePageSeesWhatIsBeingWritten(t *testing.T) {
	s := history(t)
	before, _ := s.Events(0, 1e6)
	s.Live.Show(7, "Writing a file", "a\nb", "")
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	time.AfterFunc(200*time.Millisecond, func() { s.Live.Show(7, "", "ok", "go test, busy") })
	w := httptest.NewRecorder()
	Handler(s, nil, 8421).ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:8421/events", nil))
	got := w.Body.String()
	for _, want := range []string{`event: now
data: {"run":7,"what":"Writing a file","text":"a\nb"}`, `event: now
data: {"run":7,"what":"","text":"ok","doing":"go test, busy"}`} {
		if strings.Count(got, strings.ReplaceAll(want, `\ndata`, "\ndata")) != 1 {
			t.Errorf("%s is not there exactly once", want)
		}
	}
	if after, _ := s.Events(0, 1e6); len(after) != len(before) {
		t.Error("it was stored")
	}
}

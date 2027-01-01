// Package web serves the live page. It listens on this machine only, and refuses requests that
// other websites could make through the owner's browser.
package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/krmayankk/perpetual/docs/architecture"
	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/publish"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

//go:embed ui.html
var page []byte

//go:embed xterm/xterm.js
var xtermJS []byte

//go:embed xterm/xterm.css
var xtermCSS []byte

// Handler serves the page, the event stream, the current tables and the owner's commands.
func Handler(s *store.Store, team []controller.Agent, port int) http.Handler {
	mux := http.NewServeMux()
	for path, html := range map[string][]byte{"GET /{$}": page, "GET /how": architecture.Page} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline' http://"+r.Host+"/xterm.css; "+
				"script-src 'unsafe-inline' http://"+r.Host+"/xterm.js; connect-src 'self'; frame-ancestors 'none'")
			w.Write(html)
		})
	}
	for path, f := range map[string]struct {
		kind string
		body []byte
	}{"GET /xterm.js": {"text/javascript", xtermJS}, "GET /xterm.css": {"text/css", xtermCSS}} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", f.kind+"; charset=utf-8")
			w.Write(f.body)
		})
	}
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		snap, err := s.Snapshot()
		reply(w, snap, err)
	})
	// What the agents built. It is sent as plain text, so the browser shows it and never runs it.
	projects := project.Open(s.Home)
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) {
		goal, _ := strconv.ParseInt(r.FormValue("goal"), 10, 64)
		heads, err := s.Heads()
		out := map[string]any{"commit": heads[goal], "files": []string{}, "path": projects.Path(goal)}
		if err == nil && heads[goal] != "" {
			out["files"], err = projects.Files(goal, heads[goal])
		}
		reply(w, out, err)
	})
	text := func(get func(goal int64, commit string, r *http.Request) ([]byte, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			goal, _ := strconv.ParseInt(r.FormValue("goal"), 10, 64)
			raw, err := get(goal, r.FormValue("commit"), r)
			if err != nil {
				reply(w, nil, fmt.Errorf("%w: %w", store.ErrGone, err))
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
			if len(raw) > 500_000 {
				raw = append(raw[:500_000:500_000], "\n(The rest is left out.)"...)
			}
			w.Write(raw)
		}
	}
	mux.HandleFunc("GET /file", text(func(goal int64, commit string, r *http.Request) ([]byte, error) {
		return projects.File(goal, commit, r.FormValue("path"))
	}))
	mux.HandleFunc("GET /diff", text(func(goal int64, commit string, _ *http.Request) ([]byte, error) { return projects.Diff(goal, commit) }))
	github := &publish.GitHub{Store: s, Projects: projects}
	mux.HandleFunc("GET /report", text(func(goal int64, _ string, _ *http.Request) ([]byte, error) {
		heads, err := s.Heads()
		if err != nil {
			return nil, err
		}
		var files []string
		if heads[goal] != "" {
			if files, err = projects.Files(goal, heads[goal]); err != nil {
				return nil, err
			}
		}
		report, err := publish.Report(s, goal, files)
		return []byte(report), err
	}))
	mux.HandleFunc("GET /publish", func(w http.ResponseWriter, r *http.Request) {
		goal, _ := strconv.ParseInt(r.FormValue("goal"), 10, 64)
		offer, err := github.Look(r.Context(), goal)
		reply(w, offer, err)
	})
	terminals(mux, s, projects, team)
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) { stream(w, r, s, team) })
	mux.HandleFunc("POST /command", func(w http.ResponseWriter, r *http.Request) {
		var c struct {
			ID, Do, Text  string
			Web           string // sites the planner may have pages from
			Auto          bool   // goal: build without an OK for the plan
			Plan          string // accept, decline: the event that proposed it
			Question      string // answer: the event that asked it
			Goal, Task    int64
			Account, Name string // publish
			Public        bool   // publish: only if it says so
			Report        bool   // publish: with how it was built
			Micros        int64  // budget: millionths of a dollar
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil || c.ID == "" {
			reply(w, nil, fmt.Errorf("%w: a command needs an id", store.ErrInvalid))
			return
		}
		req := store.Request{Source: "page", ID: c.ID}
		var err error
		switch c.Do {
		case "goal":
			if c.Auto {
				err = s.AddGoal(req, c.Text, c.Web)
			} else {
				err = s.DiscussGoal(req, c.Text, c.Web)
			}
		case "revise":
			err = s.Revise(req, c.Goal, c.Text)
		case "accept":
			err = s.AcceptPlan(req, c.Goal, c.Plan)
		case "decline":
			err = s.DeclinePlan(req, c.Goal, c.Plan)
		case "ask":
			err = s.Ask(req, c.Goal, c.Text)
		case "say":
			err = s.Say(req, c.Goal, c.Text)
		case "note":
			err = s.AddNote(req, c.Goal, c.Task, c.Text)
		case "answer":
			err = s.AnswerTo(req, c.Task, c.Question, c.Text)
		case "kill":
			if err = s.Kill(req, c.Goal); err == nil {
				err = errors.Join(controller.EndCancelled(s), sandbox.EndShells(s.Home, c.Goal))
			}
		case "publish":
			err = github.Publish(context.WithoutCancel(r.Context()), c.Goal, c.Account, c.Name, !c.Public, c.Report)
		case "budget":
			err = s.SetBudget(req, c.Micros)
		case "release":
			err = s.Release(req)
		default:
			err = fmt.Errorf("%w: unknown command %q", store.ErrInvalid, c.Do)
		}
		reply(w, map[string]bool{"ok": true}, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local := r.Host == fmt.Sprintf("127.0.0.1:%d", port) || r.Host == fmt.Sprintf("localhost:%d", port)
		// A browser will not send this header to another site without asking it first.
		if !local || (r.Method != "GET" && r.Header.Get("X-Perpetual") != "1") {
			http.Error(w, "local use only", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, store.ErrInvalid) {
			code = http.StatusBadRequest
		} else if errors.Is(err, store.ErrHalted) || errors.Is(err, store.ErrGone) {
			code = http.StatusConflict
		}
		w.WriteHeader(code)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}

// seen is the last thing of a stream that the page already has. The browser says so itself when it lost
// contact, and the page does when it opens the stream again.
func seen(r *http.Request) int64 {
	last, err := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if err != nil {
		last, _ = strconv.ParseInt(r.FormValue("after"), 10, 64)
	}
	return last
}

// stream sends all of history, then new events as they happen. A page that reconnects carries on
// from the last event it saw.
func stream(w http.ResponseWriter, r *http.Request, s *store.Store, team []controller.Agent) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	last := seen(r)
	names, _ := json.Marshal(team)
	fmt.Fprintf(w, "event: team\ndata: %s\n\n", names)
	flush := http.NewResponseController(w)
	beat, shown := time.Now(), map[int64]int{}
	for {
		events, err := s.Events(last, 500)
		if err != nil {
			return
		}
		for _, e := range events {
			raw, _ := json.Marshal(e)
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, raw)
			last = e.Seq
		}
		for run, m := range s.Live.Now() {
			if shown[run] != m.N && len(events) < 500 {
				raw, _ := json.Marshal(m)
				fmt.Fprintf(w, "event: now\ndata: %s\n\n", raw)
				shown[run] = m.N
			}
		}
		if time.Since(beat) > 15*time.Second {
			fmt.Fprint(w, ": still here\n\n")
			beat = time.Now()
		}
		if flush.Flush() != nil {
			return
		}
		if len(events) == 500 {
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

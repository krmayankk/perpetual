// Package web serves the live page. It listens on this machine only, and refuses requests that
// other websites could make through the owner's browser.
package web

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/krmayankk/perpetual/docs/architecture"
	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/store"
)

//go:embed ui.html
var page []byte

// Handler serves the page, the event stream, the current tables and the owner's commands.
func Handler(s *store.Store, team []controller.Agent, port int) http.Handler {
	mux := http.NewServeMux()
	for path, html := range map[string][]byte{"GET /{$}": page, "GET /how": architecture.Page} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; "+
				"script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
			w.Write(html)
		})
	}
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		snap, err := s.Snapshot()
		reply(w, snap, err)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) { stream(w, r, s, team) })
	mux.HandleFunc("POST /command", func(w http.ResponseWriter, r *http.Request) {
		var c struct {
			ID, Do, Text string
			Goal, Task   int64
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil || c.ID == "" {
			reply(w, nil, fmt.Errorf("%w: a command needs an id", store.ErrInvalid))
			return
		}
		req := store.Request{Source: "page", ID: c.ID}
		var err error
		switch c.Do {
		case "goal":
			err = s.AddGoal(req, c.Text)
		case "note":
			err = s.AddNote(req, c.Goal, c.Text)
		case "answer":
			err = s.Answer(req, c.Task, c.Text)
		case "kill":
			if err = s.Kill(req, c.Goal); err == nil {
				err = controller.EndCancelled(s)
			}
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

// stream sends all of history, then new events as they happen. A page that reconnects carries on
// from the last event it saw.
func stream(w http.ResponseWriter, r *http.Request, s *store.Store, team []controller.Agent) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	last, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	names, _ := json.Marshal(team)
	fmt.Fprintf(w, "event: team\ndata: %s\n\n", names)
	flush := http.NewResponseController(w)
	beat := time.Now()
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

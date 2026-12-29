package web

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/store"
	"github.com/krmayankk/perpetual/internal/terminal"
)

// terminals serves the owner's shells: what they type comes in as commands, and the output goes out as a
// stream. Like every command, typing needs the header that other websites cannot send.
func terminals(mux *http.ServeMux, s *store.Store, projects *project.Projects, team []controller.Agent) {
	shells := &terminal.Terminals{Store: s, Projects: projects}
	for _, a := range team {
		if a.Sandbox != nil {
			shells.Box = a.Sandbox
		}
	}
	mux.HandleFunc("POST /terminal", func(w http.ResponseWriter, r *http.Request) {
		var c struct {
			Goal, Task int64
			Do, Text   string
			Cols, Rows uint16
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&c); err != nil {
			reply(w, nil, fmt.Errorf("%w: %w", store.ErrInvalid, err))
			return
		}
		if c.Do == "open" || c.Do == "fresh" {
			sh, err := shells.Open(c.Goal, c.Task, c.Do == "fresh", c.Cols, c.Rows)
			if err != nil {
				reply(w, nil, err)
				return
			}
			reply(w, map[string]any{"dir": sh.Dir, "old": sh.Old}, nil)
			return
		}
		sh, err := shells.Get(c.Goal, c.Task), error(nil)
		switch {
		case sh == nil:
			err = fmt.Errorf("%w: this terminal is not open", store.ErrGone)
		case c.Do == "type":
			err = sh.Type(c.Text)
		case c.Do == "size":
			err = sh.Size(c.Cols, c.Rows)
		default:
			err = fmt.Errorf("%w: unknown command %q", store.ErrInvalid, c.Do)
		}
		reply(w, map[string]bool{"ok": true}, err)
	})
	mux.HandleFunc("GET /terminal", func(w http.ResponseWriter, r *http.Request) {
		goal, _ := strconv.ParseInt(r.FormValue("goal"), 10, 64)
		task, _ := strconv.ParseInt(r.FormValue("task"), 10, 64)
		sh := shells.Get(goal, task)
		if sh == nil {
			reply(w, nil, fmt.Errorf("%w: this terminal is not open", store.ErrGone))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		next, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
		flush := http.NewResponseController(w)
		for {
			out, at, ended, more := sh.After(next)
			if next = at; len(out) > 0 {
				fmt.Fprintf(w, "id: %d\ndata: %s\n\n", next, base64.StdEncoding.EncodeToString(out))
			}
			if ended {
				fmt.Fprint(w, "event: ended\ndata: \n\n")
			}
			if flush.Flush() != nil || ended {
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-more:
			}
		}
	})
}

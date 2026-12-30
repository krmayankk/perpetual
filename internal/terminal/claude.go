package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

// The terminal can reach the internet, and runs programs that agents wrote. A login must not be in there, because any of
// them could send it away. So "claude" in the terminal is Claude, below, which holds no login. It passes one question out
// through a socket, and the real Claude Code answers it in a sandbox of its own that has no network.

type answer struct {
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

// listen answers questions from the programs in one terminal, one at a time.
func (t *Terminals) listen(name string, goal int64) (socket string, shut func(), err error) {
	dir := filepath.Join(t.Store.Home, "doors")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	socket = filepath.Join(dir, "shell-"+name)
	os.Remove(socket) // left by a crash
	l, err := net.Listen("unix", socket)
	if err != nil {
		return "", nil, fmt.Errorf("could not open a way to Claude for the terminal: %w", err)
	}
	free := make(chan struct{}, 1)
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q store.Program
		say := func(a answer) { json.NewEncoder(w).Encode(a) }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&q); err != nil {
			say(answer{Error: "that is not a question, or it is too long"})
			return
		}
		select {
		case free <- struct{}{}:
			defer func() { <-free }()
		case <-r.Context().Done():
			return
		}
		text, err := t.Store.AskProgram(r.Context(), goal, q)
		if err != nil {
			say(answer{Error: err.Error()})
			return
		}
		say(answer{Text: text})
	})}
	go server.Serve(l)
	return socket, func() { server.Close() }, nil
}

// Claude stands in for the claude command in a terminal. It understands what a program needs to ask one question.
func Claude(args []string, in io.Reader, out io.Writer) error {
	q, err := question(args)
	if err != nil {
		return err
	}
	if q.Input == "" {
		raw, err := io.ReadAll(in)
		if err != nil {
			return err
		}
		q.Input = string(raw)
	}
	raw, _ := json.Marshal(q)
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sandbox.Door)
	}}}
	res, err := client.Post("http://harness/", "application/json", bytes.NewReader(raw))
	if err != nil {
		return errors.New("the harness does not answer")
	}
	defer res.Body.Close()
	var a answer
	if err := json.NewDecoder(res.Body).Decode(&a); err != nil {
		return errors.New("the harness stopped before it answered")
	}
	if a.Error != "" {
		return errors.New(a.Error)
	}
	fmt.Fprintln(out, a.Text)
	return nil
}

// question reads the options. One that it does not know is refused and not ignored, so that nobody relies on it.
func question(args []string) (q store.Program, err error) {
	print := false
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "--") {
			name, joined = args[i], false
		}
		next := func() string {
			if !joined && i+1 < len(args) {
				i++
				return args[i]
			}
			return value
		}
		switch name {
		case "-p", "--print":
			print = true
		case "--system-prompt":
			q.System = next()
		case "--output-format":
			if v := next(); v != "text" {
				return q, fmt.Errorf("in this terminal claude can only print text, not %q", v)
			}
		case "--tools":
			if v := next(); v != "" {
				return q, errors.New(`in this terminal claude has no tools, so leave out --tools, or use --tools ""`)
			}
		case "--strict-mcp-config", "--no-session-persistence":
		default:
			if strings.HasPrefix(name, "-") {
				return q, fmt.Errorf("in this terminal claude does not know %s", name)
			}
			if q.Input != "" {
				return q, errors.New("a question with spaces needs quotes")
			}
			q.Input = args[i]
		}
	}
	if !print {
		return q, errors.New(`in this terminal claude answers one question at a time: claude -p "..."`)
	}
	return q, nil
}

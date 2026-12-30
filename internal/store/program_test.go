package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// asked starts a question of a program and gives it to the guide's seat.
func asked(t *testing.T, s *Store, ctx context.Context) (*Grant, chan string) {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		text, err := s.AskProgram(ctx, 1, Program{System: "sys", Input: "a page"})
		if err != nil {
			text = "error: " + err.Error()
		}
		got <- text
	}()
	for {
		g, err := s.Next("guide", "guide", time.Minute)
		must(t, err)
		if g != nil {
			return g, got
		}
	}
}

func TestAProgramGetsOneAnswerAndNeverTroublesTheOwner(t *testing.T) {
	s := planned(t)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()

	g, got := asked(t, s, ctx)
	if p := g.Brief.Program; p == nil || p.System != "sys" || p.Input != "a page" || g.Brief.Question != "" || len(g.Brief.Steps) > 0 {
		t.Fatalf("%+v", g.Brief)
	}
	accept(t, s, g, Report{Type: "reply", Text: "h1"})
	if text := <-got; text != "h1" {
		t.Error(text)
	}

	g, got = asked(t, s, ctx) // a failure goes to the program at once
	must(t, s.Fail(g.Run, "failed", "no luck"))
	if text := <-got; text != "error: no luck" {
		t.Error(text)
	}
	if v := state(t, s, "task", g.Task); v != "abandoned" {
		t.Error(v)
	}

	g, got = asked(t, s, ctx) // the program ends, so nobody pays for the rest
	leave()
	<-got
	if _, err := s.Accept(g.Run, g.Fence, Report{Type: "reply", Text: "late"}); !errors.Is(err, ErrStale) {
		t.Error("an answer to nobody was accepted: ", err)
	}

	g, _ = asked(t, s, context.Background()) // the harness restarts
	must(t, s.DropPrograms())
	if v := state(t, s, "task", g.Task); v != "abandoned" {
		t.Error(v)
	}
	must(t, s.Kill(Request{"t", "stop"}, 1))
	if _, err := s.AskProgram(context.Background(), 1, Program{Input: "x"}); !errors.Is(err, ErrGone) {
		t.Error(err)
	}
	if _, err := s.AskProgram(context.Background(), 1, Program{Input: " "}); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

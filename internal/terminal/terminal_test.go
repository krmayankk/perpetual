package terminal

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// setup gives two goals with a verified file each, and for the first a second step that is not checked yet.
func setup(t *testing.T) *Terminals {
	if exec.Command("docker", "version").Run() != nil {
		t.Skip("no Docker here")
	}
	s, err := store.Open(t.TempDir())
	must(t, err)
	t.Cleanup(func() { sandbox.EndShells(s.Home, 0); s.Close() })
	box, err := sandbox.Open(s.Home, "/bin/true")
	must(t, err)
	p := project.Open(s.Home)
	next := func(role string) *store.Grant {
		t.Helper()
		g, err := s.Next(role, role, time.Minute)
		if err != nil || g == nil {
			t.Fatal(role, g, err)
		}
		return g
	}
	accept := func(g *store.Grant, r store.Report) {
		t.Helper()
		_, err := s.Accept(g.Run, g.Fence, r)
		must(t, err)
	}
	check := []store.Command{{Name: "c", Run: "true"}}
	for goal := int64(1); goal <= 2; goal++ {
		must(t, s.AddGoal(store.Request{Source: "t", ID: fmt.Sprint(goal)}, "x", ""))
		accept(next("planner"), store.Report{Type: "plan", Tasks: []store.Draft{{Key: "a", Title: "a", Proof: "p", Checks: check}, {Key: "b", Title: "b", Proof: "p", Checks: check, After: []string{"a"}}}})
		start, err := p.Start(goal)
		must(t, err)
		one, err := p.Add(goal, start, map[string][]byte{"file": []byte(fmt.Sprint("verified ", goal))}, "one")
		must(t, err)
		g := next("worker")
		accept(g, store.Report{Type: "handoff", Work: one})
		accept(next("verifier"), store.Report{Type: "verdict", Pass: true, Work: one, Checks: []store.Check{{Name: "c", OK: true}}})
		two, err := p.Add(goal, one, map[string][]byte{"file": []byte("unfinished")}, "two")
		must(t, err)
		accept(next("worker"), store.Report{Type: "handoff", Work: two})
		if goal == 1 { // out of the way of the second goal
			accept(next("verifier"), store.Report{Type: "verdict", Pass: false, Work: two, Checks: []store.Check{{Name: "c", Output: "no"}}})
			must(t, s.Kill(store.Request{Source: "t", ID: "stop"}, goal))
		}
	}
	return &Terminals{Store: s, Projects: p, Box: box}
}

// run types a command and returns everything the shell prints until it is done.
func run(t *testing.T, sh *Shell, command string) string {
	t.Helper()
	_, from, _, _ := sh.After(0)
	must(t, sh.Type(command+"; echo do''ne\r"))
	deadline := time.After(20 * time.Second)
	for {
		out, _, ended, more := sh.After(from)
		if text := string(out); strings.Contains(text, "done\r\n") || ended {
			return text
		}
		select {
		case <-more:
		case <-deadline:
			t.Fatalf("%s did not finish: %q", command, out)
		}
	}
}

func TestTheOwnerGetsACopyOfTheirOwn(t *testing.T) {
	shells := setup(t)
	head, err := shells.Store.Commit(1, 0)
	must(t, err)
	t.Setenv("SECRET", "canary")
	sh, err := shells.Open(1, 0, false, 100, 30)
	must(t, err)
	out := run(t, sh, "cat file; tput cols; id -u; env; ls -a / /tmp; git log --oneline")
	for _, want := range []string{"verified 1", "100", fmt.Sprint(os.Getuid()), "one"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing in %q", want, out)
		}
	}
	if strings.Contains(out, "canary") {
		t.Error("our environment is in the terminal")
	}
	// Whatever git reads its programs from cannot be changed from inside, or git would run them outside.
	out = run(t, sh, "echo mine > file; echo x > .git/hooks/pre-commit; git config core.pager x; mv .git other; touch /etc/x")
	if n := strings.Count(out, "Read-only file system") + strings.Count(out, "Device or resource busy"); n < 4 {
		t.Errorf("only %d of 4 were refused: %s", n, out)
	}
	if now, _ := shells.Store.Commit(1, 0); now != head {
		t.Error("the project has changed")
	}
	if b, _ := shells.Projects.File(1, head, "file"); string(b) != "verified 1" {
		t.Errorf("the project now holds %q", b)
	}

	// It is the same shell when the page opens it again, and the folder stays after it has ended.
	if again, err := shells.Open(1, 0, false, 80, 24); err != nil || again != sh {
		t.Error("a second shell was started", err)
	}
	must(t, sh.Type("exit\r"))
	for !sh.over() {
		<-sh.wait()
	}
	if err := sh.Type("x"); err == nil {
		t.Error("it took keys after its end")
	}
	sh, err = shells.Open(1, 0, false, 80, 24)
	must(t, err)
	if out := run(t, sh, "cat file"); !strings.Contains(out, "mine") {
		t.Errorf("the change is gone: %q", out)
	}
	sh, err = shells.Open(1, 0, true, 80, 24)
	must(t, err)
	if out := run(t, sh, "cat file"); !strings.Contains(out, "verified 1") {
		t.Errorf("not a fresh copy: %q", out)
	}
}

func TestATerminalInUnfinishedWorkAndStoppingThem(t *testing.T) {
	shells := setup(t)
	var task int64
	for id := int64(1); id < 10; id++ {
		if c, err := shells.Store.Commit(1, id); err == nil && c != "" {
			task = id
		}
	}
	step, err := shells.Open(1, task, false, 80, 24)
	must(t, err)
	if out := run(t, step, "cat file"); !strings.Contains(out, "unfinished") {
		t.Errorf("%q", out)
	}
	if _, err := shells.Open(2, task, false, 80, 24); err == nil {
		t.Error("a task of another goal was opened")
	}
	if _, err := shells.Open(9, 0, false, 80, 24); err == nil {
		t.Error("a goal that does not exist was opened")
	}
	other, err := shells.Open(2, 0, false, 80, 24)
	must(t, err)
	run(t, other, "true")
	must(t, sandbox.EndShells(shells.Store.Home, 1))
	select {
	case <-time.After(10 * time.Second):
		t.Error("it is still open")
	case <-func() chan struct{} {
		c := make(chan struct{})
		go func() {
			for !step.over() {
				<-step.wait()
			}
			close(c)
		}()
		return c
	}():
	}
	if out := run(t, other, "echo still here"); !strings.Contains(out, "still here") {
		t.Error("the terminal of another goal was ended")
	}
}

func TestOldOutputIsForgottenInOrder(t *testing.T) {
	s := &Shell{more: make(chan struct{})}
	line := strings.Repeat("x", 999) + "\n"
	for range 3000 {
		s.add([]byte(line), false)
	}
	out, next, _, _ := s.After(0)
	if next != 3_000_000 || len(out) < kept || len(out) > kept*5/4+len(line) {
		t.Errorf("%d bytes up to %d", len(out), next)
	}
	if out, _, _, _ := s.After(next - 5); string(out) != "xxxx\n" {
		t.Errorf("%q", out)
	}
	if out, _, _, _ := s.After(next); len(out) != 0 {
		t.Error("the same output twice")
	}
}

func TestTheFolderIsWholeOrNotThere(t *testing.T) {
	dir := t.TempDir()
	p := project.Open(dir)
	_, err := p.Start(1)
	must(t, err)
	if err := p.Checkout(1, strings.Repeat("0", 40), filepath.Join(dir, "play", "1")); err == nil {
		t.Error("it laid out a commit that does not exist")
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "play")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

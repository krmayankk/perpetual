package publish

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A stand-in for gh, whose repositories are folders in $HUB.
const gh1 = `#!/bin/bash
echo "$*" >>"$HUB/calls"
case "$1 $2" in
"auth status") echo "  ✓ Logged in to github.com account ann (keyring)"; echo "  X Failed to log in to github.com account bob"; exit 1;;
"auth token") [ "$6" = ann ] && echo token-of-ann;;
"repo create") [ "$GH_TOKEN" = token-of-ann ] || exit 1
	[ -e "$HUB/$3.git" ] && { echo "Name already exists on this account" >&2; exit 1; }
	git init -q --bare "$HUB/$3.git"; echo "$4" >"$HUB/$3.kind";;
"api user") echo "7+ann@users.noreply.github.com";;
api\ repos/*/branches) r=${2#repos/}; git --git-dir "$HUB/${r%/branches}.git" branch --list | wc -l;;
api\ repos/*) [ "$(cat "$HUB/${2#repos/}.kind")" = --private ] && echo true || echo false;;
esac
`

// setup makes a goal whose project holds the files, all verified.
func setup(t *testing.T, files map[string][]byte) (g *GitHub, hub string, add func(map[string][]byte)) {
	t.Helper()
	hub = t.TempDir()
	must(t, os.WriteFile(filepath.Join(hub, "gh"), []byte(gh1), 0o755))
	must(t, os.Mkdir(filepath.Join(hub, "ann"), 0o755))
	t.Setenv("PATH", hub+":"+os.Getenv("PATH"))
	t.Setenv("HUB", hub)
	s, err := store.Open(t.TempDir())
	must(t, err)
	t.Cleanup(func() { s.Close() })
	p := project.Open(s.Home)
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
	head, err := p.Start(1)
	must(t, err)
	check := []store.Command{{Name: "c", Run: "true"}}
	next := func(role string) *store.Grant {
		t.Helper()
		run, err := s.Next(role, role, time.Minute)
		if err != nil || run == nil {
			t.Fatal(role, run, err)
		}
		return run
	}
	accept := func(run *store.Grant, r store.Report) {
		t.Helper()
		_, err := s.Accept(run.Run, run.Fence, r)
		must(t, err)
	}
	accept(next("planner"), store.Report{Type: "plan", Tasks: []store.Draft{{Key: "a", Title: "a", Proof: "p", Checks: check}, {Key: "b", Title: "b", Proof: "p", Checks: check}}})
	add = func(files map[string][]byte) {
		t.Helper()
		head, err = p.Add(1, head, files, "private words of an agent")
		must(t, err)
		accept(next("worker"), store.Report{Type: "handoff", Work: head})
		accept(next("verifier"), store.Report{Type: "verdict", Pass: true, Work: head, Checks: []store.Check{{Name: "c", OK: true}}})
	}
	add(files)
	return &GitHub{Store: s, Projects: p, URL: hub}, hub, add
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatal(string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestPublishAndPushLater(t *testing.T) {
	ctx := context.Background()
	g, hub, add := setup(t, map[string][]byte{"a.txt": []byte("one"), "research/page.html": []byte("someone else's")})
	o, err := g.Look(ctx, 1)
	must(t, err)
	if len(o.Files) != 1 || len(o.LeftOut) != 1 || o.Problem != "" || o.Already != nil {
		t.Fatalf("%+v", o)
	}
	repo := filepath.Join(hub, "ann/thing.git")
	if _, err := os.Stat(repo); err == nil {
		t.Fatal("looking made a repository")
	}
	must(t, g.Publish(ctx, 1, "ann", "thing", true, false))
	must(t, g.Publish(ctx, 1, "ann", "thing", true, false)) // nothing new
	add(map[string][]byte{"b.txt": []byte("two")})
	must(t, g.Publish(ctx, 1, "bob", "ignored", false, false)) // where and how was settled
	if got := git(t, "--git-dir", repo, "ls-tree", "-r", "--name-only", "main"); got != "a.txt\nb.txt" {
		t.Errorf("published %q", got)
	}
	log := git(t, "--git-dir", repo, "log", "--format=%an %ae %s", "main")
	if line := "ann 7+ann@users.noreply.github.com Publish verified work"; log != line+"\n"+line {
		t.Errorf("history: %q", log)
	}
	if all := git(t, "--git-dir", repo, "rev-list", "--all", "--objects"); strings.Contains(all, "research") {
		t.Error("the saved pages are in its history")
	}
	calls, _ := os.ReadFile(filepath.Join(hub, "calls"))
	if n := strings.Count(string(calls), "repo create ann/thing --private"); n != 1 || strings.Contains(string(calls), "token-of-ann") {
		t.Errorf("created %d times:\n%s", n, calls)
	}
	p, err := g.Store.Publication(1)
	must(t, err)
	if heads, _ := g.Store.Heads(); p.Head != heads[1] || !p.Private || p.Repo != "ann/thing" {
		t.Errorf("%+v", p)
	}
}

func TestNothingIsPublishedByMistake(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{"key": "sk-ant-" + "oat01-abcdefghijklmnopqrstuvwxyz", "token": "x\x00ghp_" + strings.Repeat("a", 36), "private key": "-----BEGIN OPENSSH " + "PRIVATE KEY-----"} {
		t.Run(name, func(t *testing.T) {
			g, hub, _ := setup(t, map[string][]byte{"a.txt": []byte(body)})
			if err := g.Publish(ctx, 1, "ann", "x", true, false); err == nil || !strings.Contains(err.Error(), "a.txt") {
				t.Errorf("%v", err)
			}
			if _, err := os.Stat(filepath.Join(hub, "ann/x.git")); err == nil {
				t.Error("a repository was made")
			}
		})
	}
	g, hub, _ := setup(t, map[string][]byte{"a.txt": []byte("x")})
	for _, c := range [][2]string{{"ann", ""}, {"ann", ".."}, {"ann", "a/b"}, {"ann", "a b"}, {"eve", "x"}, {"ann", "x.git"}} {
		if err := g.Publish(ctx, 1, c[0], c[1], true, false); err == nil {
			t.Errorf("%v was accepted", c)
		}
	}
	// A repository that has something in it, or is less private, is left alone.
	other := filepath.Join(hub, "ann/taken.git")
	git(t, "clone", "-q", "--bare", g.Projects.Path(1), other)
	git(t, "--git-dir", other, "branch", "-f", "main", func() string { h, _ := g.Store.Heads(); return h[1] }())
	must(t, os.WriteFile(filepath.Join(hub, "ann/taken.kind"), []byte("--private"), 0o600))
	git(t, "init", "-q", "--bare", filepath.Join(hub, "ann/open.git"))
	must(t, os.WriteFile(filepath.Join(hub, "ann/open.kind"), []byte("--public"), 0o600))
	was := git(t, "--git-dir", other, "rev-parse", "main")
	for _, name := range []string{"taken", "open"} {
		if err := g.Publish(ctx, 1, "ann", name, true, false); err == nil || !strings.Contains(err.Error(), "exists already") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if git(t, "--git-dir", other, "rev-parse", "main") != was {
		t.Error("it was overwritten")
	}
}

// A crash or a lost connection at any step must not leave a repository that can never be pushed to.
func TestPublishingAgainAfterACrash(t *testing.T) {
	ctx := context.Background()
	g, hub, _ := setup(t, map[string][]byte{"a.txt": []byte("x")})
	at := g.URL
	g.URL = "/nowhere" // created and recorded, and then the push fails
	if err := g.Publish(ctx, 1, "ann", "x", true, false); err == nil {
		t.Fatal("it pushed to nowhere")
	}
	p, err := g.Store.Publication(1)
	must(t, err)
	if p == nil || p.Head != "" {
		t.Fatalf("%+v", p)
	}
	// It did arrive, but we crashed before we could record it.
	must(t, g.Projects.Push(ctx, 1, p.Pushed, filepath.Join(at, "ann/x.git"), "t"))
	g.URL = at
	must(t, g.Publish(ctx, 1, "", "", false, false))
	if n := git(t, "--git-dir", filepath.Join(hub, "ann/x.git"), "rev-list", "--count", "main"); n != "1" {
		t.Errorf("%s commits", n)
	}
	// And someone else's change on GitHub is never dropped.
	repo := filepath.Join(hub, "ann/x.git")
	theirs := git(t, "--git-dir", repo, "-c", "user.name=x", "-c", "user.email=x@x", "commit-tree", "main^{tree}", "-p", "main", "-m", "theirs")
	git(t, "--git-dir", repo, "update-ref", "refs/heads/main", theirs)
	head, err := g.Projects.Add(1, p.Pushed, map[string][]byte{"c": []byte("c")}, "m")
	must(t, err)
	if err := g.Projects.Push(ctx, 1, head, repo, "t"); err == nil || git(t, "--git-dir", repo, "rev-parse", "main") != theirs {
		t.Error("their change is gone")
	}
}

func TestTheReportIsPublishedWithTheProject(t *testing.T) {
	ctx := context.Background()
	g, hub, _ := setup(t, map[string][]byte{"README.md": []byte("# Thing\n"), "COMPARISON.md": []byte("x")})
	must(t, g.Publish(ctx, 1, "ann", "thing", true, true))
	must(t, g.Publish(ctx, 1, "ann", "thing", true, true)) // the same record gives the same report, so there is nothing new
	repo := filepath.Join(hub, "ann/thing.git")
	if n := git(t, "--git-dir", repo, "rev-list", "--count", "main"); n != "1" {
		t.Errorf("%s commits", n)
	}
	report := git(t, "--git-dir", repo, "show", "main:"+ReportFile)
	for _, want := range []string{"| Steps that passed their checks | 1 of 2 |", "[COMPARISON.md](COMPARISON.md)", "- Step 1: c"} {
		if !strings.Contains(report, want) {
			t.Errorf("%q is missing in:\n%s", want, report)
		}
	}
	if readme := git(t, "--git-dir", repo, "show", "main:README.md"); !strings.HasPrefix(readme, "# Thing") || !strings.Contains(readme, ReportFile) {
		t.Error(readme)
	}
}

func TestTheReportCountsAndDoesNotTellWhatTheOwnerWrote(t *testing.T) {
	g, _, _ := setup(t, map[string][]byte{"a": []byte("a")})
	run, err := g.Store.Next("worker", "worker", time.Minute)
	must(t, err)
	_, err = g.Store.Accept(run.Run, run.Fence, store.Report{Type: "stuck", Problem: "A <b>headline</b>", Text: "why", Need: "what"})
	must(t, err)
	must(t, g.Store.Answer(store.Request{Source: "t", ID: "secret"}, run.Task, "my private words"))
	must(t, g.Store.Ask(store.Request{Source: "t", ID: "q"}, 1, "my private question"))
	text, err := Report(g.Store, 1, nil)
	must(t, err)
	if strings.Contains(text, "private") {
		t.Error("it tells what the owner wrote")
	}
	for _, want := range []string{"- Step 2 stopped to ask the owner: A &lt;b>headline", "| Times a person had to answer | 1 |"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing in:\n%s", want, text)
		}
	}
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	if d := busy([][2]time.Time{{at(10), at(20)}, {at(0), at(5)}, {at(12), at(15)}, {at(18), at(30)}}); d != 25*time.Second {
		t.Errorf("busy for %s", d)
	}
}

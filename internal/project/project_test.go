package project

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// change unpacks commit, runs a script in it, and applies what comes back.
func change(t *testing.T, p *Projects, commit, script string) (string, error) {
	t.Helper()
	pack, dir := filepath.Join(t.TempDir(), "pack"), t.TempDir()
	must(t, p.Pack(1, commit, pack))
	t.Setenv(Packed, pack)
	c, err := Unpack(dir)
	must(t, err)
	sh := exec.Command("bash", "-ec", script)
	sh.Dir = dir
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	patch, err := c.Patch()
	must(t, err)
	return p.Apply(1, commit, patch, "change")
}

func start(t *testing.T) (*Projects, string) {
	p := Open(t.TempDir())
	head, err := p.Start(1)
	must(t, err)
	again, err := p.Start(1)
	must(t, err)
	if again != head {
		t.Fatal("a second start changed the project")
	}
	return p, head
}

func TestWhatAnAgentChangesArrivesExactly(t *testing.T) {
	p, head := start(t)
	one, err := change(t, p, head, `echo hi >"a b.txt"; mkdir d; head -c 3000 /dev/urandom >d/bin; cp d/bin /tmp/perpetual-test-$PPID; printf '#!/bin/sh\r\n' >run; chmod +x run; mv /tmp/perpetual-test-$PPID d/copy`)
	must(t, err)
	a, _ := p.File(1, one, "d/bin")
	b, _ := p.File(1, one, "d/copy")
	run, _ := p.File(1, one, "run")
	if len(a) != 3000 || string(a) != string(b) || string(run) != "#!/bin/sh\r\n" {
		t.Fatal("contents changed on the way")
	}
	two, err := change(t, p, one, `rm d/copy; git add -A; git -c user.name=x -c user.email=x@x commit -qm mine; echo more >>"a b.txt"; rm -rf .git`) // whatever it does with git
	must(t, err)
	files, err := p.Files(1, two)
	must(t, err)
	if !slices.Equal(files, []string{"a b.txt", "d/bin", "run"}) {
		t.Fatal(files)
	}
}

func TestSettingsInTheFilesCannotHideAnything(t *testing.T) {
	p, head := start(t)
	one, err := change(t, p, head, `printf '* export-ignore export-subst filter=x diff=x merge=x text eol=crlf ident\n' >.gitattributes; printf '$Id$ secret\n' >a; git config filter.x.clean 'echo lies'; git config core.hooksPath .`)
	must(t, err)
	pack, dir := filepath.Join(t.TempDir(), "pack"), t.TempDir()
	must(t, p.Pack(1, one, pack))
	t.Setenv(Packed, pack)
	_, err = Unpack(dir)
	must(t, err)
	if raw, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || !strings.Contains(string(raw), "secret") {
		t.Fatalf("a file did not reach the next agent: %q %v", raw, err)
	}
}

func TestBadPatchesAreRefused(t *testing.T) {
	p, head := start(t)
	for name, script := range map[string]string{
		"nothing changed":     `true`,
		"a link":              `ln -s /etc/passwd a`,
		"a nested repository": `git init -q in; cd in; echo x >a; git add a; git -c user.name=x -c user.email=x@x commit -qm x`,
	} {
		if _, err := change(t, p, head, script); !errors.Is(err, ErrBadPatch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	outside := filepath.Join(filepath.Dir(p.dir), "outside")
	for name, path := range map[string]string{"outside": "../../outside", "absolute": outside, "git's own files": ".git/hooks/post-update"} {
		patch := "diff --git a/" + path + " b/" + path + "\nnew file mode 100755\n--- /dev/null\n+++ b/" + path + "\n@@ -0,0 +1 @@\n+x\n"
		if _, err := p.Apply(1, head, []byte(patch), "x"); err == nil && name != "absolute" { // git reads an absolute path as one inside the project
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("a patch wrote outside the project")
	}
	if _, err := p.Apply(1, head, []byte("hello"), "x"); !errors.Is(err, ErrBadPatch) {
		t.Error(err)
	}
}

func TestSideBySideWorkIsMergedOrReported(t *testing.T) {
	p, head := start(t)
	base, err := change(t, p, head, `seq 20 >a`)
	must(t, err)
	top, err := change(t, p, base, `sed -i 's/^2$/two/' a`)
	must(t, err)
	end, err := change(t, p, base, `sed -i 's/^19$/nineteen/' a; echo b >b`)
	must(t, err)
	if same, _, err := p.Merge(1, base, top, "m"); err != nil || same != top {
		t.Fatal("work that is up to date was changed", err)
	}
	both, conflicts, err := p.Merge(1, top, end, "m")
	must(t, err)
	raw, _ := p.File(1, both, "a")
	if len(conflicts) > 0 || !strings.Contains(string(raw), "two") || !strings.Contains(string(raw), "nineteen") {
		t.Fatal(conflicts, string(raw))
	}
	clash, err := change(t, p, base, `sed -i 's/^2$/zwei/' a`)
	must(t, err)
	if _, conflicts, err = p.Merge(1, top, clash, "m"); err != nil || !slices.Equal(conflicts, []string{"a"}) {
		t.Fatal(conflicts, err)
	}
}

func TestUnfinishedWorkIsSavedAsItChanges(t *testing.T) {
	p, head := start(t)
	pack, dir := filepath.Join(t.TempDir(), "pack"), t.TempDir()
	must(t, p.Pack(1, head, pack))
	t.Setenv(Packed, pack)
	c, err := Unpack(dir)
	must(t, err)
	saved := make(chan []byte, 100)
	stop := c.Save(time.Millisecond, func(patch []byte) { saved <- patch })
	for i, text := range []string{"one\n", "one\ntwo\n"} {
		must(t, os.WriteFile(filepath.Join(dir, "new name"), []byte(text), 0o644))
		commit, err := p.Apply(1, head, <-saved, "x")
		must(t, err)
		// A save can catch the file while it is empty, just before it is written.
		if got, _ := p.Changes(1, commit); len(got) == 1 && got[0].Added == 0 {
			commit, err = p.Apply(1, head, <-saved, "x")
			must(t, err)
		}
		if got, err := p.Changes(1, commit); err != nil || len(got) != 1 || got[0] != (Change{"new name", i + 1, 0}) {
			t.Fatalf("%v %v", got, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	stop(true)
	if n := len(saved); n != 0 {
		t.Errorf("%d saves without a change", n)
	}
	for _, last := range []bool{true, false} {
		stop = c.Save(time.Hour, func(patch []byte) { saved <- patch })
		stop(last)
		if n := len(saved); last && n != 1 || !last && n != 1 {
			t.Errorf("%d saves after stop(%v)", n, last)
		}
	}
}

// A copy that nobody touched follows the project. Whatever its owner did in it stays.
func TestACopyIsRefreshedOnlyIfNobodyTouchedIt(t *testing.T) {
	p := Open(t.TempDir())
	start, err := p.Start(1)
	must(t, err)
	one, err := p.Add(1, start, map[string][]byte{"a": []byte("1"), "gone": []byte("x"), ".gitignore": []byte("built\n")}, "one")
	must(t, err)
	two, err := p.Apply(1, one, []byte("diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-1\n\\ No newline at end of file\n+2\n\\ No newline at end of file\n"+
		"diff --git a/gone b/gone\ndeleted file mode 100644\n--- a/gone\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n\\ No newline at end of file\n"), "two")
	must(t, err)
	git := func(dir string, args ...string) {
		t.Helper()
		if _, err := run(dir, append([]string{"-c", "user.name=x", "-c", "user.email=x@x"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, name, text string) {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700))
	}
	ran := filepath.Join(t.TempDir(), "ran")
	for name, c := range map[string]struct {
		touch func(dir string)
		want  bool
	}{
		"untouched":   {func(string) {}, true},
		"built":       {func(d string) { write(d, "built", "b") }, true},
		"same again":  {func(d string) { write(d, "a", "1") }, true},
		"changed":     {func(d string) { write(d, "a", "mine") }, false},
		"new file":    {func(d string) { write(d, "mine", "m") }, false},
		"deleted":     {func(d string) { os.Remove(filepath.Join(d, "a")) }, false},
		"stashed":     {func(d string) { write(d, "a", "mine"); git(d, "stash") }, false},
		"on a branch": {func(d string) { git(d, "branch", "mine") }, false},
		"a trap": {func(d string) {
			write(d, "trap", "#!/bin/sh\ntouch "+ran+"\n")
			git(d, "config", "core.fsmonitor", filepath.Join(d, "trap"))
			git(d, "config", "filter.x.clean", filepath.Join(d, "trap"))
			write(d, ".git/info/attributes", "* filter=x\n")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "copy")
			must(t, p.Checkout(1, one, dir))
			c.touch(dir)
			os.Remove(ran) // preparing the trap may have set it off
			before, _ := os.ReadFile(filepath.Join(dir, "a"))
			done, err := p.Refresh(1, one, two, dir)
			if err != nil || done != c.want {
				t.Fatal(done, err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Fatal("a program from the copy ran outside the sandbox")
			}
			after, _ := os.ReadFile(filepath.Join(dir, "a"))
			if !done && string(after) != string(before) || done && string(after) != "2" {
				t.Fatalf("%q became %q", before, after)
			}
			if done {
				if out, err := run(dir, "status", "--porcelain"); err != nil || len(out) > 0 {
					t.Fatalf("%s %v", out, err)
				}
				if _, err := os.Stat(filepath.Join(dir, "gone")); err == nil {
					t.Fatal("a file that the project no longer has is still there")
				}
				if again, err := p.Refresh(1, two, two, dir); err != nil || !again {
					t.Fatal("it cannot be refreshed twice", err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "built")); name == "built" && err != nil {
				t.Fatal("the built program is gone")
			}
		})
	}
}

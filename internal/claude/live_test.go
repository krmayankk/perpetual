package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOutputIsShownWhileACommandRuns(t *testing.T) {
	dir := t.TempDir()
	var got []string
	l := newLive(filepath.Join(dir, "*.output"), func(what, text, _ string) { got = append(got, what+"|"+text) })
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		l.look()
	}
	write("a.output", "before it is known")
	l.started("1")
	write("a.output", "one\n")
	l.look() // nothing new
	write("a.output", "one\ntwo\n")
	l.ended("1")
	write("a.output", "one\ntwo\nlate") // it is complete already
	l.started("2")
	write("a.output", "one\ntwo\nlater still") // of the command before
	write("b.output", "three")
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "c.output")); err != nil {
		t.Fatal(err)
	}
	l.look()
	if want := []string{"|one\n", "|one\ntwo\n", "|three"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestWhatItWritesIsShownAsItWrites(t *testing.T) {
	var got []string
	l := newLive("", func(what, text, _ string) { got = append(got, what+"|"+text) })
	for _, line := range []string{
		`{"type":"content_block_start","content_block":{"type":"text"}}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"Let me"}}`,
		`{"type":"content_block_start","content_block":{"type":"tool_use","name":"Write"}}`,
		`{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"content\":\"a\\nb"}}`,
		`{"type":"content_block_start","content_block":{"type":"tool_use","name":"StructuredOutput"}}`,
		`{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"a\":1"}}`,
	} {
		var p piece
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			t.Fatal(err)
		}
		l.last = time.Time{} // as if some time had passed
		l.wrote(p)
	}
	if want := []string{"Writing|Let me", `Writing a file|{"content":"a` + "\nb", "Writing its answer|6 characters so far"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestTheLoginIsNeverShownNotEvenInPart(t *testing.T) {
	const login = "sk-ant-oat01-secret"
	for _, text := range []string{"x " + login + " y", "x " + login, "x " + login[:12], login[:4]} {
		if got := without(login, text); strings.Contains(got, login[:4]) {
			t.Errorf("%q became %q", text, got)
		}
	}
	if got := without(login, "a task"); got != "a task" {
		t.Error(got)
	}
}

// Most long commands print nothing until they end, because their output goes through tail.
func TestAQuietCommandStillShowsWhatItDoes(t *testing.T) {
	var got []string
	l := newLive("", func(_, text, doing string) { got = append(got, text+"|"+doing) })
	says := "go test, busy"
	l.doing = func() string { return says }
	l.started("1")
	l.look() // too early to tell
	for range 2 {
		l.looked = time.Time{}
		l.look()
	}
	says = "go test, waiting"
	l.looked = time.Time{}
	l.look()
	l.ended("1")
	l.looked = time.Time{}
	l.look()
	if want := []string{"|go test, busy", "|go test, waiting"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestTheWatcherNamesTheProgramThatWorks(t *testing.T) {
	const login = "sk-ant-oat01-secret"
	for script, want := range map[string]string{
		"(python3 -c 'while True: pass' " + login + " | tail -1)": "python3 -c while True: pass [login], busy",
		"timeout 20 sleep 19 | tail -1":                           "sleep 19, waiting",
	} {
		c := exec.Command("bash", "-c", script)
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		w, got := &watcher{parent: os.Getpid(), login: login}, ""
		for end := time.Now().Add(10 * time.Second); got != want && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond)
			got = w.look()
		}
		syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		c.Wait()
		if got != want {
			t.Errorf("%s: %q", script, got)
		}
	}
	if got := (&watcher{parent: os.Getpid()}).look(); got != "" {
		t.Errorf("nothing runs, but it says %q", got)
	}
}

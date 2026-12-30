package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOutputIsShownWhileACommandRuns(t *testing.T) {
	dir := t.TempDir()
	var got []string
	l := newLive(filepath.Join(dir, "*.output"), func(what, text string) { got = append(got, what+"|"+text) })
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
	l := newLive("", func(what, text string) { got = append(got, what+"|"+text) })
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

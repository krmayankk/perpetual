package terminal

import "testing"

func TestClaudeKnowsItsOptionsAndRefusesOthers(t *testing.T) {
	q, err := question([]string{"-p", "--tools", "", "--strict-mcp-config", "--no-session-persistence", "--output-format=text", "--system-prompt", "a b", "hello"})
	if err != nil || q.System != "a b" || q.Input != "hello" {
		t.Error(q, err)
	}
	for _, bad := range [][]string{{}, {"hello"}, {"-p", "--tools", "Bash"}, {"-p", "--output-format", "json"}, {"-p", "--dangerous", "x"}, {"-p", "two", "words"}} {
		if q, err := question(bad); err == nil {
			t.Errorf("%q was accepted as %v", bad, q)
		}
	}
}

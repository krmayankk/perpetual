package claude

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/krmayankk/perpetual/internal/store"
)

const done = `{"type":"result","subtype":"success","structured_output":{"outcome":"done","changed":"%s"}}` + "\n"

func translate(t *testing.T, lines string) (changed string, heard []string, finished int) {
	t.Helper()
	r, err := Translate(strings.NewReader(lines), func(r store.Report) {
		if r.Type == "heard" {
			heard = append(heard, r.Note+"="+r.Text)
		}
	}, func() { finished++ }, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r.Changed, heard, finished
}

func receipt(note string) string {
	return fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":"%s","message":{"content":"x"}}`+"\n", message(note, "x")["uuid"])
}

func says(text string) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}`+"\n", text)
}

func TestNotesGetAReceiptAndAnAnswer(t *testing.T) {
	a, b := "e_0123456789abcdef", "e_fedcba9876543210"
	_, heard, _ := translate(t, `{"type":"user","isReplay":true,"uuid":"7f7f7f7f-0000-4000-8000-000000000000"}`+"\n"+ // its brief
		says("To the owner: nobody asked")+receipt(a)+receipt(b)+says("Let me see.\nTo the owner: I will drop it.\nNow the tests.")+says("To the owner: and again")+fmt.Sprintf(done, "x"))
	if want := []string{a + "=", b + "=", b + "=I will drop it."}; !slices.Equal(heard, want) {
		t.Errorf("%q", heard)
	}
}

// A note that arrives while it hands over leads to a second result, which replaces the first.
func TestTheLastResultCounts(t *testing.T) {
	changed, heard, finished := translate(t, fmt.Sprintf(done, "before")+receipt("e_0123456789abcdef")+fmt.Sprintf(done, "after"))
	if changed != "after" || len(heard) != 1 || finished != 2 {
		t.Error(changed, heard, finished)
	}
}

func TestCommandsAreShownWithTheirOutput(t *testing.T) {
	var got []store.Report
	long := strings.Repeat("a", 5000) + "the end"
	_, err := Translate(strings.NewReader(
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"1","name":"Bash","input":{"command":"go test\n./..."}},{"type":"tool_use","id":"2","name":"Read","input":{"file_path":"x"}}]}}`+"\n"+
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"2","content":"a whole file"},{"type":"tool_result","tool_use_id":"1","is_error":true,"content":[{"type":"text","text":"`+long+`"}]}]}}`+"\n"+
			fmt.Sprintf(done, "x")), func(r store.Report) { got = append(got, r) }, func() {}, nil)
	if err != nil || len(got) != 3 {
		t.Fatal(err, len(got))
	}
	if r := got[0]; r.Command != "go test\n./..." || r.Text != "Running: go test ./..." || r.Call != "1" {
		t.Errorf("%+v", r)
	}
	if r := got[2]; r.Type != "output" || r.Call != "1" || !r.Failed || len(r.Text) > 4100 || !strings.HasSuffix(r.Text, "the end") || !strings.Contains(r.Text, "1007 characters left out") {
		t.Errorf("%+v", r)
	}
}

// Models do not always use the words we asked for.
func TestAnAnswerCountsInAnyWords(t *testing.T) {
	a := "e_0123456789abcdef"
	_, heard, _ := translate(t, receipt(a)+says("There is no step 18 yet.")+says("Now the tests.")+fmt.Sprintf(done, "x"))
	if want := []string{a + "=", a + "=There is no step 18 yet."}; !slices.Equal(heard, want) {
		t.Errorf("%q", heard)
	}
}

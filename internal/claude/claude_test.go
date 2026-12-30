package claude

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const done = `{"type":"result","subtype":"success","structured_output":{"outcome":"done","changed":"%s"}}` + "\n"

func translate(t *testing.T, lines string) (changed string, heard []string, finished int) {
	t.Helper()
	r, err := Translate(strings.NewReader(lines), func(string) {}, func(note, text string) { heard = append(heard, note+"="+text) }, func() { finished++ })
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

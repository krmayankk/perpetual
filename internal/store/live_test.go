package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLiveKeepsOnlyTheEnd(t *testing.T) {
	var l Live
	l.Show(1, "", strings.Repeat("é", MaxLive)+"x", "")
	m := l.Now()[1]
	if len(m.Text) > MaxLive || !utf8.ValidString(m.Text) || !strings.HasSuffix(m.Text, "éx") {
		t.Error(len(m.Text))
	}
	l.Show(1, "", "y", "")
	if n := l.Now()[1]; n.N == m.N || n.Text != "y" {
		t.Error(n)
	}
	if l.Clear(1); len(l.Now()) != 0 {
		t.Error("still there")
	}
}

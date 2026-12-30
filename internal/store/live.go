package store

import (
	"maps"
	"strings"
	"sync"
	"unicode/utf8"
)

// Live is what agents are writing or printing at this moment, by run. It is only shown, never stored: the record gets
// every command, its output and every message once they are complete.
type Live struct {
	mu  sync.Mutex
	now map[int64]Moment
	n   int
}

// Moment is the newest piece from one run.
type Moment struct {
	N    int    `json:"-"` // differs between any two pieces
	Run  int64  `json:"run"`
	What string `json:"what"` // what it is writing, or "" for the output of a command
	Text string `json:"text"`
	// Which program is at work in the command, and whether it is busy. A command may print nothing for minutes.
	Doing string `json:"doing,omitempty"`
}

// MaxLive is how much of it is shown, counted from the end.
const MaxLive = 4000

// Tail returns the end of a text, without half a character at its start.
func Tail(s string, most int) string {
	if len(s) <= most {
		return s
	}
	s = s[len(s)-most:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// Show replaces what a run is showing. It is cut here too, because agents are not trusted.
func (l *Live) Show(run int64, what, text, doing string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.now == nil {
		l.now = map[int64]Moment{}
	}
	l.n++
	l.now[run] = Moment{N: l.n, Run: run, What: strings.ToValidUTF8(Tail(what, 100), ""), Text: strings.ToValidUTF8(Tail(text, MaxLive), ""), Doing: strings.ToValidUTF8(Tail(doing, 100), "")}
}

// Clear is for when it is complete, or the run is over.
func (l *Live) Clear(run int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.now, run)
}

func (l *Live) Now() map[int64]Moment {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.now)
}

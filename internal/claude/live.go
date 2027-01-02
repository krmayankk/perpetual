package claude

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/krmayankk/perpetual/internal/store"
)

// How often something new is shown, at most.
const pace = 300 * time.Millisecond

// How much is held to be shown. Only the end of it is.
const held = 4 * store.MaxLive

// live passes on what Claude Code is writing, and what its command is printing, before they are complete.
//
// Claude Code tells us the output of a command only when it has ended, but writes it to a file as it comes. That is
// not a documented feature. If it goes away, output appears at the end, and nothing else changes.
//
// Many commands print nothing until they end, so while one runs it also tells which program is at work in it.
type live struct {
	files string // a pattern
	show  func(what, text, doing string)
	doing func() string // which program is at work, or nil

	mu      sync.Mutex
	running map[string]bool // commands
	old     map[string]bool // files of commands that have ended
	size    map[string]int64
	what    string // it is writing
	text    strings.Builder
	last    time.Time
	printed string // by the command that runs now
	program string
	looked  time.Time
}

func newLive(files string, show func(what, text, doing string)) *live {
	return &live{files: files, show: show, running: map[string]bool{}, old: map[string]bool{}, size: map[string]int64{}}
}

// started and ended are told about every command.
func (l *live) started(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.running) == 0 {
		l.printed, l.program, l.looked = "", "", time.Now()
	}
	l.running[call] = true
}

func (l *live) ended(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if delete(l.running, call); len(l.running) == 0 {
		found, _ := filepath.Glob(l.files)
		for _, f := range found {
			l.old[f] = true
		}
	}
}

// follow looks for output until stop is closed.
func (l *live) follow(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(pace):
			l.look()
		}
	}
}

func (l *live) look() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.running) == 0 {
		return
	}
	news := false
	found, _ := filepath.Glob(l.files)
	for _, f := range found {
		i, err := os.Lstat(f)
		if err != nil || l.old[f] || !i.Mode().IsRegular() || i.Size() == l.size[f] {
			continue
		}
		l.size[f] = i.Size()
		if text := end(f, i.Size()); text != "" {
			l.printed, news = text, true
		}
	}
	if l.doing != nil && time.Since(l.looked) >= 2*time.Second {
		l.looked = time.Now()
		if program := l.doing(); program != l.program {
			l.program, news = program, true
		}
	}
	if news {
		l.show("", l.printed, l.program)
	}
}

func end(path string, size int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, _ := io.ReadAll(io.NewSectionReader(f, max(0, size-held), held))
	return string(raw)
}

// piece is a part of an answer as the model writes it.
type piece struct {
	Type  string
	Block struct{ Type, Name string } `json:"content_block"`
	Delta struct {
		Type, Text, Thinking string
		JSON                 string `json:"partial_json"`
	}
}

const answering = "Writing its answer"

var writing = map[string]string{"Bash": "Writing a command", "Write": "Writing a file", "Edit": "Changing a file", "StructuredOutput": answering}

// Tools are called with JSON. This makes the unfinished text of a file or command readable.
var unescape = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t", `\"`, `"`)

func (l *live) wrote(p piece) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch p.Type {
	case "content_block_start":
		l.text.Reset()
		if l.what = writing[p.Block.Name]; l.what == "" {
			l.what = "Writing"
		}
		if p.Block.Type == "thinking" {
			l.what = "Thinking"
		}
	case "content_block_delta":
		l.text.WriteString(p.Delta.Text + p.Delta.Thinking + p.Delta.JSON)
		if time.Since(l.last) < pace || l.text.Len() == 0 {
			return
		}
		l.last = time.Now()
		text := l.text.String()
		if p.Delta.JSON != "" {
			text = unescape.Replace(text)
		}
		if l.what == answering { // only a program can read it
			text = fmt.Sprintf("%d characters so far", len(text))
		}
		l.show(l.what, text, "")
	}
}

// without removes a login from a text that may stop in the middle of it.
func without(login, text string) string {
	if login == "" {
		return text
	}
	text = strings.ReplaceAll(text, login, "[login]")
	for n := min(len(login)-1, len(text)); n > 3; n-- {
		if strings.HasSuffix(text, login[:n]) {
			return text[:len(text)-n]
		}
	}
	return text
}

package claude

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/krmayankk/perpetual/internal/store"
)

// Patience is how long a message from the owner waits for a command to finish by itself.
const Patience = 15 * time.Second

// unread watches messages that the model has not seen. Claude Code shows it a message only between two commands, and a
// command can take many minutes. So while a message waits, a command that has run for longer than Patience is ended.
// The model then sees that it was cut off, together with the message, and can run it again.
type unread struct {
	parent int // Claude Code
	send   func(store.Report)
	mu     sync.Mutex
	since  map[string]time.Time
}

func (u *unread) add(note string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.since[note] = time.Now()
}

func (u *unread) seen(note string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.since, note)
}

func (u *unread) follow(over <-chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-over:
			return
		case <-tick.C:
		}
		waits := false
		u.mu.Lock()
		for _, at := range u.since {
			waits = waits || time.Since(at) >= Patience
		}
		u.mu.Unlock()
		if waits && endCommand(u.parent, Patience) {
			u.send(store.Report{Type: "progress", Text: "Stopped the command that was running, to read your message."})
		}
	}
}

// endCommand ends the newest command that parent has started, with all that belongs to it, if it has run for so long.
// Older ones run in the background, and do not keep the model from reading.
func endCommand(parent int, age time.Duration) bool {
	newest, began := 0, -1.0
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		stat, _ := os.ReadFile("/proc/" + d.Name() + "/stat")
		f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])) // from the third field on
		if len(f) < 20 || f[0] == "Z" || f[1] != strconv.Itoa(parent) || f[2] != d.Name() {
			continue // commands lead a group of their own
		}
		if start, _ := strconv.ParseFloat(f[19], 64); start > began {
			newest, began = pid, start
		}
	}
	var up float64
	raw, _ := os.ReadFile("/proc/uptime")
	fmt.Sscan(string(raw), &up)
	const ticks = 100 // in a second, on every Linux that Go runs on
	if newest == 0 || up-began/ticks < age.Seconds() || syscall.Kill(-newest, syscall.SIGTERM) != nil {
		return false
	}
	time.AfterFunc(time.Second, func() { syscall.Kill(-newest, syscall.SIGKILL) })
	return true
}

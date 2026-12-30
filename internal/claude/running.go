package claude

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const ticks = 100 // in a second, on every Linux that Go runs on

// process is what /proc says about one.
type process struct {
	pid, parent, group int
	start, used        float64 // in ticks: since the computer started, and of processor time
}

func processes() map[int]process {
	all := map[int]process{}
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		stat, _ := os.ReadFile("/proc/" + d.Name() + "/stat")
		f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])) // from the third field on
		if len(f) < 20 || f[0] == "Z" {
			continue
		}
		n := func(i int) float64 { v, _ := strconv.ParseFloat(f[i], 64); return v }
		all[pid] = process{pid, int(n(1)), int(n(2)), n(19), n(11) + n(12)}
	}
	return all
}

// command finds the newest command that parent has started, or 0. Commands lead a group of their own. Older ones run
// in the background.
func command(all map[int]process, parent int) int {
	newest := process{start: -1}
	for _, p := range all {
		if p.parent == parent && p.group == p.pid && p.start > newest.start {
			newest = p
		}
	}
	return newest.pid
}

// watcher tells what a command is doing that prints nothing, as when its output goes through tail.
type watcher struct {
	parent int    // Claude Code
	login  string // never shown, not even in part
	used   map[int]float64
	at     time.Time
}

// These only start others, or wait for them.
var helpers = map[string]bool{"bash": true, "sh": true, "timeout": true, "tail": true, "head": true, "tee": true, "xargs": true, "time": true, "env": true, "cat": true, "grep": true, "sort": true}

// look returns the program that did most since the last look, such as "go test ./..., busy". It is "" if there is
// nothing worth telling.
func (w *watcher) look() string {
	all := processes()
	top := command(all, w.parent)
	used, seconds := map[int]float64{}, time.Since(w.at).Seconds()
	var of []process
	total := 0.0
	for _, p := range all {
		if top == 0 || !belongs(all, p, top) {
			continue
		}
		used[p.pid] = p.used
		was, known := w.used[p.pid]
		if !known {
			was = p.used
		}
		p.used -= was // from here on: since the last look
		total += p.used
		if n := called(p.pid, w.login); n != "" && !helpers[strings.Fields(n)[0]] {
			of = append(of, p)
		}
	}
	first := w.used == nil
	w.used, w.at = used, time.Now()
	if len(of) == 0 {
		return ""
	}
	most := slices.MaxFunc(of, func(a, b process) int {
		return cmp.Or(cmp.Compare(a.used, b.used), cmp.Compare(a.start, b.start), cmp.Compare(a.pid, b.pid))
	})
	text := called(most.pid, w.login)
	switch {
	case text == "" || first: // it has just ended, or there is nothing to compare with yet
		return text
	case total/ticks/seconds > 0.05:
		return text + ", busy"
	}
	return text + ", waiting"
}

func belongs(all map[int]process, p process, top int) bool {
	for range 100 {
		if p.pid == top || p.group == top {
			return true
		}
		next, ok := all[p.parent]
		if !ok {
			return false
		}
		p = next
	}
	return false
}

// called is a short form of a process's command line. The login goes before it is cut, or a part of it could stay.
func called(pid int, login string) string {
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	line := strings.ReplaceAll(string(raw), "\x00", " ")
	if login != "" {
		line = strings.ReplaceAll(line, login, "[login]")
	}
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	f[0] = filepath.Base(f[0])
	text := []rune(strings.ToValidUTF8(strings.Join(f, " "), ""))
	if len(text) > 60 {
		text = append(text[:59], '…')
	}
	return string(text)
}

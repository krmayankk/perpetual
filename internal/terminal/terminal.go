// Package terminal gives the owner a shell in a copy of a project, inside a sandbox. The copy is an
// ordinary folder of theirs, so what they do there never touches the work of the agents.
package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

// kept is how much output a page that opens later still gets to see.
const kept = 1 << 20

// Terminals are the shells that are open, at most one for each copy.
type Terminals struct {
	Store    *store.Store
	Projects *project.Projects
	Box      *sandbox.Sandbox // nil without Docker
	mu       sync.Mutex
	open     map[string]*Shell
}

// Shell is one shell. Its output is numbered in bytes from the start.
type Shell struct {
	Dir  string // the copy, on this computer
	Old  bool   // the project has newer files than the copy
	shut func() // closes its way to Claude
	New  bool   // the copy has just been given the newest files
	tty  *os.File

	mu    sync.Mutex
	out   []byte
	first int64 // number of the first byte in out
	ended bool
	more  chan struct{} // closed when there is more
}

func (t *Terminals) place(goal, task int64) (name, dir string) {
	name = fmt.Sprint(goal)
	if task != 0 {
		name += fmt.Sprint("-step-", task)
	}
	return name, filepath.Join(t.Store.Home, "play", name)
}

// Open returns the shell in the copy of the goal's verified files, or of a task's unfinished ones. It
// makes the copy and starts the shell if needed. fresh throws the copy away first.
func (t *Terminals) Open(goal, task int64, fresh bool, cols, rows uint16) (*Shell, error) {
	if t.Box == nil {
		return nil, fmt.Errorf("%w: a terminal needs the sandbox, which is off", store.ErrInvalid)
	}
	commit, err := t.Store.Commit(goal, task)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		return nil, fmt.Errorf("%w: there are no files yet", store.ErrGone)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	name, dir := t.place(goal, task)
	sh := t.open[name]
	if sh != nil && fresh {
		sh.end(t.Box, name)
		sh = nil
	}
	if fresh {
		if err := os.RemoveAll(dir); err != nil {
			return nil, fmt.Errorf("the old copy could not be removed: %w", err)
		}
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if err := t.Projects.Checkout(goal, commit, dir); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dir+".commit", []byte(commit), 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	was, _ := os.ReadFile(dir + ".commit")
	old, updated := string(was) != commit, false
	if old && (sh == nil || sh.over()) { // an open shell holds on to the files
		if updated, err = t.Projects.Refresh(goal, string(was), commit, dir); err == nil && updated {
			old, err = false, os.WriteFile(dir+".commit", []byte(commit), 0o600)
		}
		if err != nil {
			return nil, err
		}
	}
	if sh == nil || sh.over() {
		if sh != nil && sh.shut != nil {
			sh.shut()
		}
		socket, shut, err := t.listen(name, goal)
		if err != nil {
			return nil, err
		}
		if sh, err = start(t.Box, name, goal, dir, socket, cols, rows); err != nil {
			shut()
			return nil, err
		}
		sh.shut = shut
		if t.open == nil {
			t.open = map[string]*Shell{}
		}
		t.open[name] = sh
	}
	sh.Old, sh.New = old, updated
	return sh, sh.Size(cols, rows)
}

// Get returns a shell that is open, or nil.
func (t *Terminals) Get(goal, task int64) *Shell {
	t.mu.Lock()
	defer t.mu.Unlock()
	name, _ := t.place(goal, task)
	return t.open[name]
}

func control(f *os.File, request uintptr, arg unsafe.Pointer) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var e syscall.Errno
	if err := c.Control(func(fd uintptr) { _, _, e = syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(arg)) }); err != nil {
		return err
	}
	if e != 0 {
		return e
	}
	return nil
}

func start(box *sandbox.Sandbox, name string, goal int64, dir, socket string, cols, rows uint16) (*Shell, error) {
	tty, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	var number, unlock int32
	err = errors.Join(control(tty, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)), control(tty, syscall.TIOCGPTN, unsafe.Pointer(&number)))
	var end *os.File
	if err == nil {
		end, err = os.OpenFile(fmt.Sprint("/dev/pts/", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	}
	if err != nil {
		tty.Close()
		return nil, err
	}
	defer end.Close()
	sh := &Shell{Dir: dir, tty: tty, more: make(chan struct{})}
	if err := sh.Size(cols, rows); err != nil {
		tty.Close()
		return nil, err
	}
	args := box.Shell(name, goal, dir, socket)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = end, end, end
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		tty.Close()
		return nil, err
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := tty.Read(buf)
			sh.add(buf[:n], err != nil)
			if err != nil { // the kernel says so when the last program that uses it has ended
				break
			}
		}
		cmd.Wait()
		tty.Close()
	}()
	return sh, nil
}

func (s *Shell) add(b []byte, ended bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out = append(s.out, b...)
	if extra := len(s.out) - kept; extra > kept/4 { // not on every byte
		s.out, s.first = append([]byte(nil), s.out[extra:]...), s.first+int64(extra)
	}
	s.ended = s.ended || ended
	close(s.more)
	s.more = make(chan struct{})
}

func (s *Shell) over() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

func (s *Shell) end(box *sandbox.Sandbox, name string) {
	box.EndShell(name)
	for !s.over() {
		<-s.wait()
	}
}

func (s *Shell) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		c := make(chan struct{})
		close(c)
		return c
	}
	return s.more
}

// After returns the output from byte number from on, and the number of the next byte. more is closed when
// there is more to get.
func (s *Shell) After(from int64) (out []byte, next int64, ended bool, more <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next = s.first + int64(len(s.out))
	if from < s.first || from > next {
		from = s.first
	}
	return append([]byte(nil), s.out[from-s.first:]...), next, s.ended, s.more
}

// Type sends what the owner typed.
func (s *Shell) Type(text string) error {
	if s.over() {
		return fmt.Errorf("%w: this terminal has ended", store.ErrGone)
	}
	_, err := io.Copy(s.tty, strings.NewReader(text))
	return err
}

// Size tells the programs inside how large the terminal is.
func (s *Shell) Size(cols, rows uint16) error {
	if cols < 2 || rows < 2 || cols > 1000 || rows > 1000 {
		return fmt.Errorf("%w: a terminal cannot be %d by %d", store.ErrInvalid, cols, rows)
	}
	if s.over() {
		return nil
	}
	size := [4]uint16{rows, cols}
	return control(s.tty, syscall.TIOCSWINSZ, unsafe.Pointer(&size))
}

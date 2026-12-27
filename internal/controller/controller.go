// Package controller hands tasks to agents, keeps their leases alive and ends them. It is
// ordinary code: no model decides who works, whether a result counts, or when to stop.
package controller

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/krmayankk/perpetual/internal/door"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

// Agent is one place in the team. Its command is started afresh for every run: it reads one
// brief from stdin as a line of JSON, and writes reports to stdout, one JSON object per line.
type Agent struct {
	Name    string            `json:"name"`
	Role    string            `json:"role"`
	Command []string          `json:"-"`
	Sandbox *sandbox.Sandbox  `json:"sandbox"` // nil runs it as an ordinary process: scripted agents only
	Show    map[string]string `json:"-"`       // files it may read, and where it sees them
	Door    *door.Door        `json:"door"`    // its way to a model, or nil
}

type Controller struct {
	Store  *store.Store
	Team   []Agent
	Env    []string      // everything the agents' environment contains
	Lease  time.Duration // a run that cannot renew within this loses its task
	MaxRun time.Duration
	Tick   time.Duration

	mu   sync.Mutex
	busy map[string]*process // by agent name
	wg   sync.WaitGroup
}

type process struct {
	run  int64
	kill func()
}

// Run works until ctx ends, then ends every agent.
func (c *Controller) Run(ctx context.Context) error {
	c.busy = map[string]*process{}
	if err := c.recover(); err != nil {
		return err
	}
	tick := time.NewTicker(c.Tick)
	defer tick.Stop()
	for {
		if err := c.step(); err != nil {
			log.Print("controller: ", err)
		}
		select {
		case <-ctx.Done():
			c.mu.Lock()
			for _, p := range c.busy {
				c.Store.Fail(p.run, "lost", "the harness was closed")
				p.kill()
			}
			c.mu.Unlock()
			c.wg.Wait()
			return nil
		case <-tick.C:
		}
	}
}

// recover puts back the tasks of runs that were alive when the controller last stopped.
func (c *Controller) recover() error {
	every := func(int64) bool { return true }
	if err := errors.Join(endAll(c.Store, every), sandbox.Remove(c.Store.Home, every)); err != nil {
		return err
	}
	running, err := c.Store.Running()
	for run := range running {
		err = errors.Join(err, c.Store.Fail(run, "lost", "the harness restarted"))
	}
	return err
}

// step compares what should be running with what is, then hands out work.
func (c *Controller) step() error {
	running, err := c.Store.Running()
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.busy {
		expired, alive := running[p.run]
		if alive && !expired {
			continue
		}
		p.kill()
		if expired {
			c.Store.Fail(p.run, "lost", "the agent went quiet and lost its lease")
		}
	}
	for _, a := range c.Team {
		if c.busy[a.Name] != nil {
			continue
		}
		g, err := c.Store.Next(a.Name, a.Role, c.Lease)
		if err != nil {
			return err
		}
		if g == nil {
			continue
		}
		p := &process{run: g.Run, kill: func() {}}
		c.busy[a.Name] = p
		started := make(chan struct{})
		c.wg.Go(func() {
			// The kernel ends the agent if the thread that started it dies, so hold on to it.
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			c.work(a, g, p, started)
			c.mu.Lock()
			delete(c.busy, a.Name)
			c.mu.Unlock()
		})
		<-started
	}
	return nil
}

// work runs one agent process from start to end. It closes started once p.kill is usable.
func (c *Controller) work(a Agent, g *store.Grant, p *process, started chan struct{}) {
	mark, command := tag(c.Store)+strconv.FormatInt(g.Run, 10), a.Command
	env := append(slices.Clone(c.Env), mark)
	if a.Sandbox != nil {
		socket := ""
		if a.Door != nil {
			var shut func()
			var err error
			if socket, shut, err = a.Door.Open(g.Run, g.Fence); err != nil {
				close(started)
				c.Store.Fail(g.Run, "failed", err.Error())
				return
			}
			defer shut()
		}
		command = a.Sandbox.Command(g.Run, env, a.Command, a.Show, socket)
		env = append(os.Environ(), mark) // for the docker command itself, not for what runs inside
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = time.Second
	var stderr tail
	cmd.Stderr = &stderr
	stdin, err1 := cmd.StdinPipe()
	stdout, err2 := cmd.StdoutPipe()
	if err := errors.Join(err1, err2); err != nil {
		close(started)
		c.Store.Fail(g.Run, "failed", err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		close(started)
		c.Store.Fail(g.Run, "failed", "could not start: "+err.Error())
		return
	}
	pid := cmd.Process.Pid
	var once sync.Once
	p.kill = func() {
		once.Do(func() {
			syscall.Kill(-pid, syscall.SIGKILL) // the whole group
			stdout.Close()
		})
	}
	close(started)
	defer func() {
		p.kill()
		cmd.Wait()
		// Whatever it left behind.
		mine := func(run int64) bool { return run == g.Run }
		endAll(c.Store, mine)
		if a.Sandbox != nil {
			sandbox.Remove(c.Store.Home, mine)
		}
	}()

	// The agent does nothing until it has its brief, and gets that only if the run is still wanted.
	if err := c.Store.Attach(g, pid); err != nil {
		return
	}
	if err := json.NewEncoder(stdin).Encode(g.Brief); err != nil {
		c.Store.Fail(g.Run, "failed", "it closed before reading its brief")
		return
	}
	stop := make(chan struct{})
	defer close(stop)
	go c.renew(g, p, stop)
	late := time.AfterFunc(c.MaxRun, func() {
		c.Store.Fail(g.Run, "failed", fmt.Sprintf("it ran longer than %s", c.MaxRun))
		p.kill()
	})
	defer late.Stop()

	why := c.listen(g, stdout)
	if why == "" {
		return // it gave its result
	}
	// Its last words may still be on their way. They are all here once it has ended.
	p.kill()
	cmd.Wait()
	if s := stderr.String(); s != "" {
		why += ": " + s
	}
	c.Store.Fail(g.Run, "failed", why) // does nothing if the run was already stopped
}

// listen applies reports until the result arrives. It returns why the run failed, or "".
func (c *Controller) listen(g *store.Grant, out io.Reader) string {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var r store.Report
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			return "it sent something that is not a report"
		}
		done, err := c.Store.Accept(g.Run, g.Fence, r)
		switch {
		case errors.Is(err, store.ErrStale):
			c.Store.Refused(g.Run, r)
			return "it lost its task"
		case err != nil:
			return err.Error()
		case done:
			return ""
		}
	}
	return "it ended without a result"
}

func (c *Controller) renew(g *store.Grant, p *process, stop chan struct{}) {
	t := time.NewTicker(c.Lease / 3)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if errors.Is(c.Store.Renew(g.Run, g.Fence, c.Lease), store.ErrStale) {
				p.kill()
				return
			}
		}
	}
}

// EndCancelled ends the processes of stopped runs. It needs only the database, so `perpetual kill`
// works when the harness itself is stuck.
func EndCancelled(s *store.Store) error {
	stopped, err := s.Runs("cancelled")
	if err != nil {
		return err
	}
	if len(stopped) == 0 {
		return nil
	}
	match := func(run int64) bool { return slices.Contains(stopped, run) }
	// First the processes, straight through the kernel, so this does not depend on Docker answering.
	return errors.Join(endAll(s, match), sandbox.Remove(s.Home, match))
}

// tag starts the environment variable that marks every process of a run. Children inherit it, so
// they are found even after leaving the agent's process group. One that wipes its environment is
// not found, but in a sandbox it still ends: the kernel ends a container with its first process.
func tag(s *store.Store) string { return "PERPETUAL_RUN=" + s.Home + "#" }

// endAll ends every process of the runs that match, looking again until none is left, because a
// process may start another while we look.
func endAll(s *store.Store, match func(run int64) bool) error {
	mark := []byte(tag(s))
	for range 100 {
		found := false
		dirs, err := os.ReadDir("/proc")
		if err != nil {
			return err
		}
		for _, d := range dirs {
			pid, err := strconv.Atoi(d.Name())
			if err != nil || pid == os.Getpid() {
				continue
			}
			env, _ := os.ReadFile("/proc/" + d.Name() + "/environ") // empty if it is another user's, or already dead
			for _, v := range bytes.Split(env, []byte{0}) {
				id, ours := bytes.CutPrefix(v, mark)
				if run, err := strconv.ParseInt(string(id), 10, 64); ours && err == nil && match(run) {
					syscall.Kill(pid, syscall.SIGKILL)
					found = true
				}
			}
		}
		if !found {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return errors.New("some agent processes will not end")
}

// tail keeps the last part of what is written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if n := len(t.buf) - 2000; n > 0 {
		t.buf = t.buf[n:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

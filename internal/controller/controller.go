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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/krmayankk/perpetual/internal/door"
	"github.com/krmayankk/perpetual/internal/fetch"
	"github.com/krmayankk/perpetual/internal/project"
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
	Env     []string          `json:"-"`       // more for its environment
	Secret  string            `json:"secret"`  // the name of a variable holding a login that it needs, and must never hand over
	Checks  bool              `json:"checks"`  // it runs each check in a sandbox of its own
	Door    *door.Door        `json:"door"`    // its way to a model, or nil
}

type Controller struct {
	Store    *store.Store
	Projects *project.Projects
	Team     []Agent
	Web      Web           // downloads pages for planners
	Env      []string      // everything the agents' environment contains
	Lease    time.Duration // a run that cannot renew within this loses its task
	MaxRun   time.Duration
	Tick     time.Duration

	mu   sync.Mutex
	busy map[string]*process // by agent name
	over time.Time           // when a run in a sandbox last ended
	wg   sync.WaitGroup
}

// Web is fetch.Fetcher, or a stand-in for it in tests.
type Web interface {
	Get(ctx context.Context, sites string, urls []string) []fetch.Page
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
	c.wg.Go(func() { c.sweep(ctx) })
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

// sweep removes containers that turn up late. If a run is ended while Docker is still making its container, Docker
// may finish making it after we looked. Nothing ever starts in it, but it would stay.
func (c *Controller) sweep(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		c.mu.Lock()
		recent := time.Since(c.over) < time.Minute
		c.mu.Unlock()
		if !recent {
			continue
		}
		// A run is recorded before its container is made, so one that is not running now is over.
		err := sandbox.Remove(c.Store.Home, func(run int64) bool {
			running, err := c.Store.Running()
			_, on := running[run]
			return err == nil && !on
		})
		if err != nil {
			log.Print("controller: ", err)
		}
	}
}

// recover puts back the tasks of runs that were alive when the controller last stopped.
func (c *Controller) recover() error {
	every := func(int64) bool { return true }
	if err := errors.Join(endAll(c.Store, every), sandbox.Remove(c.Store.Home, every)); err != nil {
		return err
	}
	for _, dir := range []string{"packs", "scratch"} {
		if err := os.RemoveAll(filepath.Join(c.Store.Home, dir)); err != nil {
			return err
		}
	}
	if err := c.Store.DropPrograms(); err != nil {
		return err
	}
	heads, err := c.Store.Heads()
	if err != nil {
		return err
	}
	for goal, head := range heads { // in case we crashed between the two
		if err := c.Projects.Publish(goal, head); err != nil {
			log.Print("controller: ", err)
		}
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
	env := append(append(slices.Clone(c.Env), a.Env...), mark)
	files, err := c.files(g)
	if err != nil || files == nil {
		close(started)
		if err != nil {
			c.Store.Fail(g.Run, "failed", err.Error())
		}
		return
	}
	defer files.remove()
	show := maps.Clone(a.Show)
	if a.Sandbox != nil && files.pack != "" {
		if show == nil {
			show = map[string]string{}
		}
		show[files.pack] = sandbox.Files
		env = append(env, project.Packed+"="+sandbox.Files)
	} else if files.pack != "" {
		env = append(env, project.Packed+"="+files.pack)
	}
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
		if a.Secret != "" {
			env = append(env, a.Secret)
			files.secret = os.Getenv(a.Secret)
		}
		command = a.Sandbox.Command(g.Run, env, a.Command, show, socket)
		env = append(os.Environ(), mark) // for the docker command itself, not for what runs inside
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Env, cmd.Dir = env, files.scratch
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
	ctx, cancel := context.WithCancel(context.Background()) // for what we do on its behalf
	p.kill = func() {
		once.Do(func() {
			cancel()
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
			c.mu.Lock()
			c.over = time.Now()
			c.mu.Unlock()
		}
	}()

	// The agent does nothing until it has its brief, and gets that only if the run is still wanted.
	if err := c.Store.Attach(g, pid); err != nil {
		return
	}
	g.Brief.Until = time.Now().Add(c.MaxRun).UTC().Format("15:04 UTC")
	if err := json.NewEncoder(stdin).Encode(g.Brief); err != nil {
		c.Store.Fail(g.Run, "failed", "it closed before reading its brief")
		return
	}
	stop := make(chan struct{})
	defer close(stop)
	go c.renew(g, p, stop)
	if a.Role == "worker" || a.Role == "planner" {
		go c.tell(g, stdin, stop)
	}
	late := time.AfterFunc(c.MaxRun, func() {
		c.Store.Fail(g.Run, store.Late, fmt.Sprintf("the time for one try is up: an agent may work for %v minutes at a time", c.MaxRun.Minutes()))
		p.kill()
	})
	defer late.Stop()

	why := c.listen(ctx, g, files, stdout)
	if why == "" {
		return // it gave its result
	}
	// Its last words may still be on their way. They are all here once it has ended.
	p.kill()
	cmd.Wait()
	if s := stderr.String(); s != "" && !files.leaks([]byte(s)) {
		why += ": " + s
	}
	c.Store.Fail(g.Run, "failed", why) // does nothing if the run was already stopped
}

// listen applies reports until the result arrives. It returns why the run failed, or "".
func (c *Controller) listen(ctx context.Context, g *store.Grant, f *files, out io.Reader) string {
	defer c.Store.Live.Clear(g.Run)
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 32<<20)
	for lines.Scan() {
		var r store.Report
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			return "it sent something that is not a report"
		}
		if f.leaks(lines.Bytes()) {
			return leaked
		}
		if r.Type == "live" {
			c.Store.Live.Show(g.Run, r.What, r.Text, r.Doing)
			continue
		}
		if r.Type != "saved" && r.Type != "heard" { // before it is in the record, so that a page never sees the piece after the whole
			c.Store.Live.Clear(g.Run)
		}
		if r.Type == "saved" {
			if ok, err := c.save(g, f, &r); err != nil {
				return err.Error()
			} else if !ok {
				continue
			}
		} else {
			r.Work = f.commit
		}
		// Nothing changed is fine if its copy held an earlier try: it says that one was right, so check it again.
		if r.Type == "handoff" && (len(r.Patch) > 0 || !f.tried) {
			var err error
			if r.Work, err = c.Projects.Apply(g.Goal, f.commit, r.Patch, g.Brief.Task+"\n\n"+r.Changed); err != nil {
				return err.Error()
			}
			if found, err := c.holds(g, f, r.Work); err != nil {
				return err.Error()
			} else if found {
				return leaked
			}
		}
		done, err := c.Store.Accept(g.Run, g.Fence, r)
		switch {
		case errors.Is(err, store.ErrStale):
			c.Store.Refused(g.Run, r)
			return "it lost its task"
		case err != nil:
			if errors.Is(err, store.ErrInvalid) && r.Type == "plan" { // it need not start over
				sent, _ := json.Marshal(map[string]any{"text": r.Text, "about": r.About, "tasks": r.Tasks, "drop": r.Drop, "asks": r.Asks})
				if err := c.Store.Explain(g.Run, fmt.Sprintf("%v\n\nThis is the plan that was refused. If the rest of it is right, repair it and send it again:\n\n%s", err, sent)); err != nil {
					log.Print("controller: ", err)
				}
			}
			return err.Error()
		case r.Type == "look":
			if err := c.look(ctx, g, f, r); err != nil {
				return err.Error()
			}
			return ""
		case done:
			if heads, err := c.Store.Heads(); r.Type == "verdict" && err == nil && heads[g.Goal] == r.Work {
				if err := c.Projects.Publish(g.Goal, r.Work); err != nil {
					log.Print("controller: ", err)
				}
			}
			return ""
		}
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return "what it sent is too large"
	}
	return "it ended without a result"
}

// holds looks for the agent's login in the files, because a patch may hold them compressed.
func (c *Controller) holds(g *store.Grant, f *files, commit string) (bool, error) {
	if f.secret == "" {
		return false, nil
	}
	return c.Projects.Holds(g.Goal, commit, f.secret)
}

// save keeps unfinished files. It returns false for files we would not accept: halfway, that is not a failure.
func (c *Controller) save(g *store.Grant, f *files, r *store.Report) (ok bool, err error) {
	r.Work, err = c.Projects.Apply(g.Goal, f.commit, r.Patch, "Unfinished: "+g.Brief.Task)
	if errors.Is(err, project.ErrBadPatch) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if found, err := c.holds(g, f, r.Work); err != nil || found {
		return false, err
	}
	r.Files, err = c.Projects.Changes(g.Goal, r.Work)
	return err == nil, err
}

// look downloads the pages a planner asked for and puts them into the project.
//
// What a planner reads could be written to trick it into sending something out in an address. So it may
// make up addresses only while it has read nothing. After that, it can only follow links.
func (c *Controller) look(ctx context.Context, g *store.Grant, f *files, r store.Report) error {
	pages, err := c.Store.Pages(g.Goal)
	if err != nil {
		return err
	}
	var links map[string]bool
	for _, p := range pages {
		if p.File == "" {
			continue
		}
		if links == nil {
			said := g.Brief.Goal + "\n" + strings.Join(g.Brief.Notes, "\n")
			for _, l := range g.Brief.Talk { // not what the planner itself said
				if strings.HasPrefix(l, store.OwnerSays) {
					said += "\n" + l
				}
			}
			links = fetch.Links("", []byte(said))
		}
		text, err := c.Projects.File(g.Goal, f.commit, p.File)
		if err != nil {
			return err
		}
		maps.Copy(links, fetch.Links(p.URL, text))
	}
	var ask []string
	refused := []fetch.Page{}
	for _, u := range r.URLs {
		if links != nil && !links[fetch.Plain(u)] {
			refused = append(refused, fetch.Page{URL: u, Why: "after the first pages, only links found in them or in the goal can be followed"})
			continue
		}
		ask = append(ask, fetch.Plain(u))
	}
	got := c.Web.Get(ctx, g.Brief.Web, ask)
	if err := ctx.Err(); err != nil {
		return err
	}
	base := f.commit
	if base == "" {
		if base, err = c.Projects.Start(g.Goal); err != nil {
			return err
		}
	}
	add := map[string][]byte{}
	for i, p := range got {
		if p.File != "" {
			got[i].File = free(p.File, slices.Concat(pages, got[:i]))
			add[got[i].File] = p.Body
		}
	}
	got = append(got, refused...)
	list, err := json.MarshalIndent(append(pages, got...), "", "  ")
	if err != nil {
		return err
	}
	add[fetch.Folder+"/pages.json"] = append(list, '\n')
	head, err := c.Projects.Add(g.Goal, base, add, "Save web pages for the plan")
	if err != nil {
		return err
	}
	if err := c.Store.Saved(g, head, got); err != nil {
		return err
	}
	return c.Projects.Publish(g.Goal, head)
}

// free makes sure that a page does not replace an earlier one.
func free(file string, pages []fetch.Page) string {
	for slices.ContainsFunc(pages, func(p fetch.Page) bool { return p.File == file }) {
		file = fetch.Folder + "/more-" + strings.TrimPrefix(file, fetch.Folder+"/")
	}
	return file
}

// files is what a run works on: a commit, packed for the agent to unpack.
type files struct {
	commit, pack, scratch, secret string
	tried                         bool // the commit holds an earlier try that is not accepted yet
}

const leaked = "it tried to hand over its login, so its work was thrown away"

// leaks looks for the agent's login in what it sent. It finds the login as it is and not in
// disguise, so it stops accidents and not a determined agent.
func (f *files) leaks(sent []byte) bool {
	return f.secret != "" && bytes.Contains(sent, []byte(f.secret))
}

func (f *files) remove() {
	if f.pack != "" {
		os.Remove(f.pack)
	}
	os.RemoveAll(f.scratch)
}

// files prepares the project for a run. It returns nil if there is nothing to do after all.
func (c *Controller) files(g *store.Grant) (*files, error) {
	f := &files{scratch: filepath.Join(c.Store.Home, "scratch", fmt.Sprint(g.Run))}
	if err := os.MkdirAll(f.scratch, 0o700); err != nil {
		return nil, err
	}
	if g.Brief.Role == "planner" || g.Brief.Role == "guide" {
		if f.commit = g.Head; g.Work != "" { // for a guide, the files of a step that is stuck
			f.commit = g.Work
		}
		if f.commit == "" { // for a planner, the pages it asked for
			return f, nil
		}
		return f, c.pack(g, f)
	}
	head := g.Head
	if head == "" {
		var err error
		if head, err = c.Projects.Start(g.Goal); err != nil {
			return nil, err
		}
	}
	f.commit = head
	if g.Work != "" { // the last try, together with what others finished since
		commit, conflicts, err := c.Projects.Merge(g.Goal, head, g.Work, "Merge: "+g.Brief.Task)
		if err != nil {
			return nil, err
		}
		if len(conflicts) > 0 && g.Brief.Role == "verifier" {
			f.remove()
			return nil, c.Store.Clashed(g, conflicts)
		}
		if len(conflicts) == 0 {
			f.commit, f.tried = commit, true
		} else {
			g.Brief.Resume = nil // it cannot be combined with what others finished, so it starts again
		}
	} else if g.Brief.Role == "verifier" {
		return nil, errors.New("there is nothing to check")
	}
	return f, c.pack(g, f)
}

func (c *Controller) pack(g *store.Grant, f *files) error {
	packs := filepath.Join(c.Store.Home, "packs")
	if err := os.MkdirAll(packs, 0o700); err != nil {
		return err
	}
	f.pack = filepath.Join(packs, fmt.Sprint(g.Run))
	return c.Projects.Pack(g.Goal, f.commit, f.pack)
}

// tell passes on what the owner says while the agent is at work. An agent that does not listen holds up
// nobody but this: writing to it ends when it does.
func (c *Controller) tell(g *store.Grant, to io.Writer, stop chan struct{}) {
	t := time.NewTicker(c.Tick)
	defer t.Stop()
	last := g.Noted
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		notes, err := c.Store.Notes(g.Goal, g.Task, last)
		if err != nil {
			log.Print("controller: ", err)
		}
		for _, n := range notes {
			if json.NewEncoder(to).Encode(n) != nil {
				return
			}
			last = n.Seq
		}
	}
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

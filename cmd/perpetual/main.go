// Command perpetual runs the harness and stops it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/krmayankk/perpetual/internal/check"
	"github.com/krmayankk/perpetual/internal/claude"
	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/door"
	"github.com/krmayankk/perpetual/internal/fake"
	"github.com/krmayankk/perpetual/internal/fetch"
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
	"github.com/krmayankk/perpetual/internal/terminal"
	"github.com/krmayankk/perpetual/internal/web"
)

const usage = `Usage:
  perpetual serve [--port 8421]     start the harness and the live page. Agents run in a sandbox,
                                    which needs Docker. --sandbox=false turns it off
    --agents claude --budget 10     let your own Claude Code plan and build. It signs in with
                                    CLAUDE_CODE_OAUTH_TOKEN, your subscription, or with
                                    ANTHROPIC_API_KEY, which never enters the sandbox. The budget is
                                    in dollars at list prices, for everything ever run with this data.
                                    You can change it on the page. Without it, the last one stays
    --workers 2                     how many build at the same time
    --provider fake                 with Claude Code: a made-up model that is free
  perpetual kill [goal number]      stop everything, or one goal, even if the harness is stuck
  perpetual release                 let new goals in again after stopping everything

Set PERPETUAL_HOME to keep its data somewhere other than ~/.perpetual.
`

func main() {
	if filepath.Base(os.Args[0]) == "claude" { // in the owner's terminal
		if err := terminal.Claude(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "claude:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "perpetual:", err)
		os.Exit(1)
	}
}

// Started by the harness itself, with an empty environment, so without a home.
var hidden = map[string]bool{"fake-agent": true, "claude-agent": true, "check-agent": true, "check": true, "inside": true, "fake-build": true}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	home := os.Getenv("PERPETUAL_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil && !hidden[args[0]] {
			return err
		}
		home = filepath.Join(user, ".perpetual")
	}
	req := store.Request{Source: "terminal", ID: fmt.Sprint(time.Now().UnixNano())}
	switch args[0] {
	case "serve":
		return serve(home, args[1:])
	case "fake-agent":
		pace, err := time.ParseDuration(os.Getenv("PERPETUAL_PACE"))
		if err != nil {
			return err
		}
		return fake.Run(os.Stdin, os.Stdout, pace)
	case "claude-agent":
		return claude.Run(os.Stdin, os.Stdout, args[1])
	case "fake-build":
		return fake.Build(args[1], args[2] == "again")
	case "check-agent":
		var box *sandbox.Sandbox
		if len(args) > 1 {
			self, err := os.Executable()
			if err == nil {
				box, err = sandbox.Open(args[1], self)
			}
			if err != nil {
				return err
			}
		}
		return check.Agent(os.Stdin, os.Stdout, box)
	case "check":
		check.Inside(args[1])
	case "inside":
		return sandbox.Inside(args[1:])
	case "kill":
		var goal int64
		if len(args) > 1 && args[1] != "all" {
			if _, err := fmt.Sscan(args[1], &goal); err != nil || goal < 1 {
				return fmt.Errorf("%q is not a goal number", args[1])
			}
		}
		s, err := store.Open(home)
		if err != nil {
			return err
		}
		defer s.Close()
		if err := errors.Join(s.Kill(req, goal), controller.EndCancelled(s), sandbox.EndShells(s.Home, goal)); err != nil {
			return err
		}
		if goal != 0 {
			fmt.Printf("Goal %d is stopped.\n", goal)
		} else {
			fmt.Println("Everything is stopped. Nothing new starts until `perpetual release`.")
		}
		return nil
	case "release":
		s, err := store.Open(home)
		if err != nil {
			return err
		}
		defer s.Close()
		if err := s.Release(req); err != nil {
			return err
		}
		fmt.Println("New goals are welcome. Whatever was stopped stays stopped.")
		return nil
	}
	fmt.Print(usage)
	return fmt.Errorf("unknown command %q", args[0])
}

func serve(home string, args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	port := flags.Int("port", 8421, "port for the live page")
	pace := flags.Duration("pace", 1500*time.Millisecond, "how long each step of the scripted agents takes")
	sandboxed := flags.Bool("sandbox", true, "run each agent in a container of its own")
	agents := flags.String("agents", "scripted", "who plans and builds: scripted or claude")
	workers := flags.Int("workers", 2, "how many workers build at the same time")
	model := flags.String("model", "claude-opus-5-6", "the model that Claude Code uses")
	provider := flags.String("provider", "https://api.anthropic.com", "where the model is, or fake")
	budget := flags.Float64("budget", 0, "dollars that may be spent in all, counting earlier runs with the same data")
	if err := flags.Parse(args); err != nil {
		return err
	}
	s, err := store.Open(home)
	if err != nil {
		return err
	}
	defer s.Close()
	lock, err := os.OpenFile(filepath.Join(home, "perpetual.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return fmt.Errorf("already running with the data in %s", home)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	command, where := []string{self, "fake-agent"}, "not sandboxed"
	var box *sandbox.Sandbox
	if *sandboxed {
		if box, err = sandbox.Open(s.Home, self); err != nil {
			return fmt.Errorf("%w\nThe scripted agents are harmless, so you can also run with --sandbox=false", err)
		}
		command, where = []string{sandbox.Binary, "fake-agent"}, "sandboxed"
	}
	if *workers < 1 || *workers > 8 {
		return errors.New("there can be 1 to 8 workers")
	}
	about := fmt.Sprintf("a demo team, %s: free, and it always builds a small calculator", where)
	like := controller.Agent{Command: command, Sandbox: box}
	switch *agents {
	case "scripted":
	case "claude":
		if like, about, err = realAgent(box, &door.Door{Store: s, Upstream: *provider, Model: *model}); err != nil {
			return err
		}
		if err := setBudget(s, *budget); err != nil {
			return err
		}
	default:
		return fmt.Errorf("the agents are scripted or claude, not %q", *agents)
	}
	seat := func(name, role string) controller.Agent {
		a := like
		a.Name, a.Role = name, role
		return a
	}
	team := []controller.Agent{seat("planner", "planner")}
	for i := range *workers {
		team = append(team, seat(fmt.Sprint("worker-", i+1), "worker"))
	}
	team = append(team, seat("guide", "guide"), verifier(self, s.Home, box != nil))
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return err
	}
	if box != nil { // those of a harness that crashed, and later our own
		sandbox.EndShells(s.Home, 0)
		defer sandbox.EndShells(s.Home, 0)
	}
	projects := project.Open(s.Home)
	*port = listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: web.Handler(s, team, *port), ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(listener)
	defer server.Close()
	fmt.Printf("Open http://127.0.0.1:%d  (%s)\n", *port, about)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &controller.Controller{Store: s, Projects: projects, Team: team, Web: fetch.New(), Env: []string{"PERPETUAL_PACE=" + pace.String()},
		Lease: 15 * time.Second, MaxRun: 45 * time.Minute, Tick: 50 * time.Millisecond}
	return c.Run(ctx)
}

// setBudget applies the budget of the command line, if there is one. Without it, the last one stays.
func setBudget(s *store.Store, dollars float64) error {
	now, err := s.Budget()
	if err != nil {
		return err
	}
	if dollars == 0 && now > 0 || int64(dollars*1e6) == now && now > 0 {
		return nil
	}
	if dollars <= 0 {
		return errors.New("say how much may be used, for example --budget 10")
	}
	return s.SetBudget(store.Request{Source: "start", ID: time.Now().Format(time.RFC3339Nano)}, int64(dollars*1e6))
}

// verifier runs as an ordinary process, because it is our own code and starts the sandboxes.
func verifier(self, home string, sandboxed bool) controller.Agent {
	a := controller.Agent{Name: "verifier", Role: "verifier", Command: []string{self, "check-agent"}, Checks: sandboxed}
	if sandboxed {
		a.Command = append(a.Command, home)
	}
	for _, name := range []string{"PATH", "HOME", "XDG_RUNTIME_DIR", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG"} { // to find Docker
		if v, set := os.LookupEnv(name); set {
			a.Env = append(a.Env, name+"="+v)
		}
	}
	return a
}

// realAgent is Claude Code in a sandbox, with a door to its model.
func realAgent(box *sandbox.Sandbox, d *door.Door) (a controller.Agent, about string, err error) {
	if box == nil {
		return a, "", errors.New("a real model runs in the sandbox or not at all")
	}
	if _, ok := door.Prices[d.Model]; !ok {
		return a, "", fmt.Errorf("the price of %q is not known, so its spending cannot be limited", d.Model)
	}
	path, err := exec.LookPath("claude")
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return a, "", fmt.Errorf("Claude Code is not installed: %w", err)
	}
	a = controller.Agent{Command: []string{sandbox.Binary, "claude-agent", d.Model}, Show: map[string]string{path: claude.Program}, Sandbox: box, Door: d}
	key, login := os.Getenv("ANTHROPIC_API_KEY"), os.Getenv(claude.Login)
	if d.Upstream == "fake" {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return a, "", err
		}
		go http.Serve(l, fake.Provider(nil))
		d.Upstream, d.Free = "http://"+l.Addr().String(), true
		key = "made-up"
		if login != "" { // no real one goes near a made-up model
			login = "made-up-login-0123456789"
			if err := os.Setenv(claude.Login, login); err != nil {
				return a, "", err
			}
		}
	}
	d.Sign = func(h http.Header) { h.Set("X-Api-Key", key) }
	how := "your API key"
	switch {
	case login != "":
		how = "your subscription"
		d.Login, a.Secret = login, claude.Login
	case key == "":
		return a, "", fmt.Errorf("sign in by setting %s or ANTHROPIC_API_KEY, or try --provider fake", claude.Login)
	}
	if d.Free {
		return a, "the real Claude Code with a made-up model: free, and it always builds a small calculator", nil
	}
	return a, fmt.Sprintf("Claude Code with %s, on %s", d.Model, how), nil
}

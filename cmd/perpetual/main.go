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
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
	"github.com/krmayankk/perpetual/internal/web"
)

const usage = `Usage:
  perpetual serve [--port 8421]     start the harness and the live page. Agents run in a sandbox,
                                    which needs Docker. --sandbox=false turns it off
    --planner claude --budget 2     let your own Claude Code do the planning, for at most $2 in all.
                                    Put the API key in ANTHROPIC_API_KEY. It never enters the sandbox
    --provider fake                 with the above: a made-up model that is free
  perpetual kill [goal number]      stop everything, or one goal, even if the harness is stuck
  perpetual release                 let new goals in again after stopping everything

Set PERPETUAL_HOME to keep its data somewhere other than ~/.perpetual.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "perpetual:", err)
		os.Exit(1)
	}
}

// Started by the harness itself, with an empty environment, so without a home.
var hidden = map[string]bool{"fake-agent": true, "claude-agent": true, "check-agent": true, "check": true, "inside": true}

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
		if err := errors.Join(s.Kill(req, goal), controller.EndCancelled(s)); err != nil {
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
	planner := flags.String("planner", "scripted", "scripted or claude")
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
	var team []controller.Agent
	for _, a := range [][2]string{{"planner", "planner"}, {"worker-1", "worker"}, {"worker-2", "worker"}, {"verifier", "verifier"}} {
		if a[1] == "verifier" {
			team = append(team, verifier(self, s.Home, box != nil))
			continue
		}
		team = append(team, controller.Agent{Name: a[0], Role: a[1], Command: command, Sandbox: box})
	}
	about := fmt.Sprintf("scripted agents, %s: free, and they always build a calculator", where)
	if *planner == "claude" {
		d := &door.Door{Store: s, Upstream: *provider, Model: *model, Limit: int64(*budget * 1e6)}
		if about, err = realPlanner(&team[0], d, box); err != nil {
			return err
		}
		if d.Upstream == *provider {
			team = team[:1] // the scripted workers can only build the calculator
		}
	} else if *planner != "scripted" {
		return fmt.Errorf("the planner is scripted or claude, not %q", *planner)
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return err
	}
	projects := project.Open(s.Home)
	*port = listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: web.Handler(s, team, *port), ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(listener)
	defer server.Close()
	fmt.Printf("Open http://127.0.0.1:%d  (%s)\n", *port, about)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &controller.Controller{Store: s, Projects: projects, Team: team, Env: []string{"PERPETUAL_PACE=" + pace.String()},
		Lease: 15 * time.Second, MaxRun: 45 * time.Minute, Tick: 50 * time.Millisecond}
	return c.Run(ctx)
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

// realPlanner puts Claude Code in the planner's place, with a door to its model.
func realPlanner(a *controller.Agent, d *door.Door, box *sandbox.Sandbox) (about string, err error) {
	if box == nil {
		return "", errors.New("a real model runs in the sandbox or not at all")
	}
	if _, ok := door.Prices[d.Model]; !ok {
		return "", fmt.Errorf("the price of %q is not known, so its spending cannot be limited", d.Model)
	}
	if d.Limit <= 0 {
		return "", errors.New("say how much may be spent, for example --budget 2")
	}
	path, err := exec.LookPath("claude")
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return "", fmt.Errorf("Claude Code is not installed: %w", err)
	}
	about = fmt.Sprintf("Claude Code plans with %s, for at most $%.2f in all. Nothing builds the plan yet", d.Model, float64(d.Limit)/1e6)
	d.Sign = func(h http.Header) { h.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY")) }
	if d.Upstream == "fake" {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		go http.Serve(l, fake.Provider(nil))
		d.Upstream, d.Sign = "http://"+l.Addr().String(), func(http.Header) {}
		d.Free = true
		about = "the real Claude Code plans, with a made-up model: free, and it always plans a calculator"
	} else if os.Getenv("ANTHROPIC_API_KEY") == "" {
		return "", errors.New("put your API key in ANTHROPIC_API_KEY, or try --provider fake")
	}
	a.Command, a.Show, a.Door = []string{sandbox.Binary, "claude-agent", d.Model}, map[string]string{path: claude.Program}, d
	return about, nil
}

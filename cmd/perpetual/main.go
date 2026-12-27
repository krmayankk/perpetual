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
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/krmayankk/perpetual/internal/controller"
	"github.com/krmayankk/perpetual/internal/fake"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
	"github.com/krmayankk/perpetual/internal/web"
)

const usage = `Usage:
  perpetual serve [--port 8421]     start the harness and the live page. Agents run in a sandbox,
                                    which needs Docker. --sandbox=false turns it off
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

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	home := os.Getenv("PERPETUAL_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil && args[0] != "fake-agent" && args[0] != "inside" {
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
		team = append(team, controller.Agent{Name: a[0], Role: a[1], Command: command, Sandbox: box})
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		return err
	}
	*port = listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: web.Handler(s, team, *port), ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(listener)
	defer server.Close()
	fmt.Printf("Open http://127.0.0.1:%d  (scripted agents, %s: free, and they always build a calculator)\n", *port, where)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &controller.Controller{Store: s, Team: team, Env: []string{"PERPETUAL_PACE=" + pace.String()},
		Lease: 15 * time.Second, MaxRun: 45 * time.Minute, Tick: 50 * time.Millisecond}
	return c.Run(ctx)
}

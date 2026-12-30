// Package sandbox runs each agent in a container of its own: no network, none of our files or
// keys, no extra rights, and limits on what it can use up.
package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed Dockerfile
var dockerfile []byte

// Where things are found inside the sandbox. Nothing else of ours is there.
const (
	Binary = "/perpetual"            // this program
	Door   = "/door"                 // the socket that leads out, for agents that have one
	Files  = "/files"                // its copy of the project, packed
	Out    = "http://127.0.0.1:8080" // where the agent finds that door
)

// Sandbox starts containers for the harness whose data is in Home.
type Sandbox struct {
	home, image, binary string
}

// Label marks the containers of the harness with this home.
func Label(home string) string { return hash([]byte(home)) }

func hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:8]) }

// Open checks that Docker works and builds the image the first time. binary is this program.
func Open(home, binary string) (*Sandbox, error) {
	if out, err := exec.Command("docker", "version", "-f", "{{.Server.Version}}").CombinedOutput(); err != nil {
		return nil, fmt.Errorf("the sandbox needs Docker, which did not answer: %s", bytes.TrimSpace(out))
	}
	// Otherwise code could take over the program that watches it from inside, and end it with success.
	if raw, _ := os.ReadFile("/proc/sys/kernel/yama/ptrace_scope"); strings.TrimSpace(string(raw)) == "0" || len(raw) == 0 {
		return nil, errors.New("the sandbox needs the kernel setting kernel.yama.ptrace_scope to be 1 or more")
	}
	image := "perpetual-sandbox:" + hash(dockerfile)
	if exec.Command("docker", "image", "inspect", image).Run() != nil {
		fmt.Println("Building the sandbox image. This happens once and takes a few minutes.")
		build := exec.Command("docker", "build", "-t", image, "-")
		build.Stdin, build.Stderr = bytes.NewReader(dockerfile), os.Stderr
		if err := build.Run(); err != nil {
			return nil, fmt.Errorf("could not build the sandbox image: %w", err)
		}
	}
	return &Sandbox{home, image, binary}, nil
}

// Command returns the command that runs an agent in a new container. env is everything the
// agent's environment contains. show maps files here to where the agent sees them, read-only.
// socket is the agent's way out, or "".
func (s *Sandbox) Command(run int64, env, agent []string, show map[string]string, socket string) []string {
	args := []string{"docker", "run", "-i", "--rm", "--pull", "never", "--log-driver", "none",
		"--label", "perpetual.home=" + Label(s.home), "--label", fmt.Sprint("perpetual.run=", run),
		"--network", "none", "--dns", "127.0.0.1", // or Docker copies in the address of our name server
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "512", "--memory", "2g", "--memory-swap", "2g", "--cpus", "2", "--ulimit", "core=0",
		"--read-only", "--tmpfs", "/tmp:exec,size=512m,mode=1777", "--tmpfs", fmt.Sprintf("/work:exec,size=1g,mode=700,uid=%d,gid=%d", os.Getuid(), os.Getgid()), "-w", "/work", "-e", "HOME=/tmp",
		"--mount", "type=bind,readonly,src=" + s.binary + ",dst=" + Binary}
	for from, to := range show {
		args = append(args, "--mount", "type=bind,readonly,src="+from+",dst="+to)
	}
	if socket != "" {
		args = append(args, "--mount", "type=bind,readonly,src="+socket+",dst="+Door)
	}
	for _, v := range env { // a name alone takes its value from our own environment, so that it is on no command line
		args = append(args, "-e", v)
	}
	return append(append(args, s.image, Binary, "inside"), agent...)
}

// Shell returns the command for a terminal of the owner's, in the folder dir. It needs a terminal around
// it. Unlike an agent it can reach the internet. It cannot write to the folder's own git data, because
// git would later run programs that are named in there, outside of the sandbox.
//
// claude in there is this program, which passes a question on to socket. See terminal.Claude.
func (s *Sandbox) Shell(name string, goal int64, dir, socket string) []string {
	return []string{"docker", "run", "-it", "--rm", "--init", "--pull", "never", "--log-driver", "none", "--name", shellName(s.home, name),
		"--label", "perpetual.shell=" + Label(s.home), "--label", fmt.Sprint("perpetual.goal=", goal),
		"--hostname", "sandbox", "--detach-keys", "ctrl-@,ctrl-@,ctrl-@",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "512", "--memory", "4g", "--memory-swap", "4g", "--cpus", "4", "--ulimit", "core=0", "--shm-size", "512m",
		"--read-only", "--tmpfs", "/tmp:exec,size=2g,mode=1777", "-w", "/work",
		"-e", "HOME=/tmp", "-e", "TERM=xterm-256color", "-e", "COLORTERM=truecolor", "-e", "LANG=C.UTF-8", "-e", `PS1=\[\e[1;36m\]\W\[\e[0m\] $ `,
		"--mount", "type=bind,src=" + dir + ",dst=/work", "--mount", "type=bind,readonly,src=" + dir + "/.git,dst=/work/.git",
		"--mount", "type=bind,readonly,src=" + s.binary + ",dst=/usr/local/bin/claude", "--mount", "type=bind,readonly,src=" + socket + ",dst=" + Door,
		s.image, "bash", "--noprofile", "--norc"}
}

func shellName(home, name string) string { return "perpetual-shell-" + Label(home) + "-" + name }

// EndShell ends one terminal.
func (s *Sandbox) EndShell(name string) {
	exec.Command("docker", "rm", "-f", shellName(s.home, name)).Run()
}

// EndShells ends the terminals of a goal, or with 0 all of them. Without Docker there are none.
func EndShells(home string, goal int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	args := []string{"ps", "-aq", "--filter", "label=perpetual.shell=" + Label(home)}
	if goal != 0 {
		args = append(args, "--filter", fmt.Sprint("label=perpetual.goal=", goal))
	}
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if ids := strings.Fields(string(out)); err == nil && len(ids) > 0 {
		exec.CommandContext(ctx, "docker", append([]string{"rm", "-f"}, ids...)...).Run()
	}
	if ctx.Err() != nil {
		return errors.New("Docker is not answering, so a terminal may still be open")
	}
	return nil
}

// Inside is the first process of the container. It passes input on to the agent and ends when the
// agent does. It also ends when the harness goes away, which closes the input, and the kernel then
// ends everything else in the container.
func Inside(agent []string) error {
	if _, err := os.Stat(Door); err == nil {
		if err := carry(); err != nil {
			return err
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	path, err := exec.LookPath(agent[0])
	if err != nil {
		return err
	}
	pid, err := syscall.ForkExec(path, agent, &syscall.ProcAttr{Env: os.Environ(), Files: []uintptr{r.Fd(), 1, 2}})
	if err != nil {
		return err
	}
	r.Close()
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := os.Stdin.Read(buf)
			w.Write(buf[:n]) // fails if the agent stopped reading, which is its own business
			if err != nil {
				os.Exit(1)
			}
		}
	}()

	for { // the first process also has to collect every orphan
		var status syscall.WaitStatus
		switch got, err := syscall.Wait4(-1, &status, 0, nil); {
		case err != nil && err != syscall.EINTR:
			return err
		case got == pid && status.Signaled():
			os.Exit(128 + int(status.Signal()))
		case got == pid:
			os.Exit(status.ExitStatus())
		}
	}
}

// carry passes connections from inside the container to the door. The container has no network, so
// this address is reachable only from within it.
func carry() error {
	l, err := net.Listen("tcp", strings.TrimPrefix(Out, "http://"))
	if err != nil {
		return err
	}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				out, err := net.Dial("unix", Door)
				if err != nil {
					return
				}
				defer out.Close()
				go func() { io.Copy(out, in); out.(*net.UnixConn).CloseWrite() }()
				io.Copy(in, out)
			}()
		}
	}()
	return nil
}

// Remove clears away the containers of the runs that match. Their processes should be dead already;
// this catches a container that was still being created. Without Docker there is nothing to clear.
func Remove(home string, match func(run int64) bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for {
		out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "label=perpetual.home="+Label(home),
			"--format", `{{.ID}} {{.Label "perpetual.run"}}`).Output()
		if ctx.Err() != nil {
			return errors.New("the agents were ended, but Docker is not answering, so an empty container may be left")
		}
		if err != nil {
			return nil // no Docker here, or it is not running
		}
		var ids []string
		for _, line := range strings.Split(string(out), "\n") {
			id, run, _ := strings.Cut(line, " ")
			if n, err := strconv.ParseInt(run, 10, 64); err == nil && match(n) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		// Fails harmlessly for those that are being removed already, so look again.
		exec.CommandContext(ctx, "docker", append([]string{"rm", "-f"}, ids...)...).Run()
		time.Sleep(10 * time.Millisecond)
	}
}

// Package check is the verifier. It runs the commands that were fixed when the task was planned, on a
// fresh copy of exactly what was handed over. There is no model in it.
//
// Every command gets a sandbox of its own, and whether it passed is read from outside. So the code
// being checked can print what it likes, but it cannot report its own success.
package check

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

// Limit is how long one check may take. It only ends what hangs. Good work must not fail because the tests of a project
// have grown, or because the machine is busy.
var Limit = 10 * time.Minute

// They do not depend on each other, so a few run side by side.
const atOnce = 4

const broken = 97 // exit code of Inside when it could not even begin

// Agent reads a brief and gives a verdict. Without a sandbox it is for scripted agents only.
func Agent(in io.Reader, out io.Writer, box *sandbox.Sandbox) error {
	var b store.Brief
	if err := json.NewDecoder(in).Decode(&b); err != nil {
		return err
	}
	if len(b.Checks) == 0 {
		return errors.New("this task was planned without checks")
	}
	enc := json.NewEncoder(out)
	var line sync.Mutex
	say := func(text string) {
		line.Lock()
		defer line.Unlock()
		enc.Encode(store.Report{Type: "progress", Text: text})
	}
	over, mu := 0, sync.Mutex{}
	all := append(b.Checks, b.Keep...)
	verdict := store.Report{Type: "verdict", Pass: true, Checks: make([]store.Check, len(all))}
	errs := make([]error, len(all))
	var wg sync.WaitGroup
	free := make(chan struct{}, atOnce)
	for i, c := range all {
		if i == len(b.Checks) {
			say(fmt.Sprintf("Making sure that finished work still passes: %d more checks", len(b.Keep)))
		}
		if i < len(b.Checks) {
			say(fmt.Sprintf("Check %d of %d: %s", i+1, len(b.Checks), c.Name))
		}
		free <- struct{}{}
		wg.Go(func() {
			defer func() { <-free }()
			ok, output, err := one(box, c.Run)
			verdict.Checks[i], errs[i] = store.Check{Name: c.Name, OK: ok, Output: output}, err
			mu.Lock()
			defer mu.Unlock()
			if over++; over < len(all) {
				say(fmt.Sprintf("%d of %d checks are done. %s: %s", over, len(all), map[bool]string{true: "Passed", false: "Did not pass"}[ok], c.Name))
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, c := range verdict.Checks {
		verdict.Pass = verdict.Pass && c.OK
	}
	return enc.Encode(verdict)
}

func one(box *sandbox.Sandbox, command string) (ok bool, output string, err error) {
	self, err := os.Executable()
	if err != nil {
		return false, "", err
	}
	mark := os.Getenv("PERPETUAL_RUN")
	pack := os.Getenv(project.Packed)
	argv := []string{self, "check", command}
	cmd := &exec.Cmd{}
	if box != nil {
		run, err := strconv.ParseInt(mark[strings.LastIndex(mark, "#")+1:], 10, 64)
		if err != nil {
			return false, "", errors.New("a check belongs to a run")
		}
		argv = box.Command(run, []string{"PERPETUAL_RUN=" + mark, project.Packed + "=" + sandbox.Files},
			[]string{sandbox.Binary, "check", command}, map[string]string{pack: sandbox.Files}, "")
	} else {
		if cmd.Dir, err = os.MkdirTemp(".", "check"); err != nil {
			return false, "", err
		}
		defer os.RemoveAll(cmd.Dir)
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return false, "", err
	}
	cmd.Path, cmd.Args = path, argv
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: box == nil} // so that all of it can be ended
	said := &tail{}
	cmd.Stdout, cmd.Stderr = said, said
	line, err := cmd.StdinPipe() // held open: the sandbox ends when it closes
	if err != nil {
		return false, "", err
	}
	defer line.Close()
	if err := cmd.Start(); err != nil {
		return false, "", err
	}
	slow := false
	var mu sync.Mutex
	timer := time.AfterFunc(Limit, func() {
		mu.Lock()
		slow = true
		mu.Unlock()
		cmd.Process.Kill()
	})
	err = cmd.Wait()
	timer.Stop()
	if box == nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	mu.Lock()
	defer mu.Unlock()
	switch code := cmd.ProcessState.ExitCode(); {
	case slow:
		return false, "It took longer than " + Limit.String() + ". " + said.String(), nil
	case code == broken || box != nil && code == 125: // Docker could not start it
		return false, "", errors.New("the check could not begin: " + said.String())
	default:
		return code == 0 && (err == nil || errors.Is(err, exec.ErrWaitDelay)), said.String(), nil
	}
}

// Inside is the start of one check: it unpacks the project here and becomes the command.
func Inside(command string) {
	if _, err := project.Unpack("."); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(broken)
	}
	bash, err := exec.LookPath("bash")
	if err == nil {
		err = syscall.Exec(bash, []string{"bash", "-c", command}, os.Environ())
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(broken)
}

// tail keeps the end of what is written to it.
type tail struct{ buf []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if n := len(t.buf) - 4000; n > 0 {
		t.buf = append([]byte(nil), t.buf[n:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(strings.ToValidUTF8(string(t.buf), "?")) }

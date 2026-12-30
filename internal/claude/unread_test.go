package claude

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestOnlyTheNewestCommandIsEnded(t *testing.T) {
	start := func(own bool) (*exec.Cmd, chan error) {
		c := exec.Command("bash", "-c", "trap '' TERM; sleep 60; sleep 60")
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: own}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		over := make(chan error, 1)
		go func() { over <- c.Wait() }()
		t.Cleanup(func() { c.Process.Kill() })
		return c, over
	}
	_, background := start(true)
	time.Sleep(50 * time.Millisecond)
	_, newest := start(true)
	_, helper := start(false) // such as a server that belongs to Claude Code
	if endCommand(os.Getpid(), time.Minute) {
		t.Fatal("a young command was ended")
	}
	if !endCommand(os.Getpid(), 0) {
		t.Fatal("nothing was ended")
	}
	select {
	case <-newest:
	case <-time.After(3 * time.Second):
		t.Fatal("it still runs, although it ignores the polite way")
	}
	select {
	case <-background:
		t.Error("the one in the background was ended too")
	case <-helper:
		t.Error("something that is no command was ended")
	case <-time.After(100 * time.Millisecond):
	}
}

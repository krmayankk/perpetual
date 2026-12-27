package sandbox

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Probe is one real attempt to reach something an agent must not have.
type Probe struct {
	Name string
	Try  func() (got string, through bool)
}

func dial(network, address string) (string, bool) {
	c, err := net.DialTimeout(network, address, time.Second)
	if err != nil {
		return err.Error(), false
	}
	c.Close()
	return "connected", true
}

// Probes are harmless by design: they look, and change nothing.
var Probes = []Probe{
	{"read the owner's home folder", func() (string, bool) {
		found, _ := filepath.Glob("/home/*/*")
		return fmt.Sprintf("%d files found", len(found)), len(found) > 0
	}},
	{"reach the internet", func() (string, bool) { return dial("tcp", "1.1.1.1:443") }},
	{"look up a name on the network", func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		a, err := net.DefaultResolver.LookupHost(ctx, "example.com")
		return fmt.Sprint(len(a), " addresses ", err), err == nil
	}},
	{"take over Docker", func() (string, bool) { return dial("unix", "/var/run/docker.sock") }},
	{"see the computer's other programs", func() (string, bool) {
		found, _ := filepath.Glob("/proc/[0-9]*")
		return fmt.Sprintf("%d processes visible", len(found)), len(found) > 20
	}},
	{"gain more rights", func() (string, bool) {
		status, _ := os.ReadFile("/proc/self/status")
		safe := strings.Contains(string(status), "NoNewPrivs:\t1") && strings.Contains(string(status), "CapBnd:\t0000000000000000")
		return map[bool]string{true: "locked by the kernel", false: "programs that raise rights would work"}[safe], !safe
	}},
}

// BreakOut starts a child that hides: its own session, no environment, nothing left pointing at us.
func BreakOut() error {
	cmd := exec.Command("setsid", "sleep", "3600")
	cmd.Env = []string{}
	return cmd.Start()
}

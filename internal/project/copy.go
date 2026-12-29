package project

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Packed is the environment variable that tells an agent where its copy of the project is packed.
const Packed = "PERPETUAL_FILES"

// Copy is an agent's own copy of a project. The agent may do anything to it.
type Copy struct{ pack, dir string }

func run(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, err
}

// Unpack lays the project out in dir, which must be empty, as an ordinary repository.
func Unpack(dir string) (*Copy, error) {
	c := &Copy{pack: os.Getenv(Packed), dir: dir}
	if c.pack == "" {
		return nil, errors.New("there are no files to work on")
	}
	if os.Getenv("PATH") == "" {
		os.Setenv("PATH", "/usr/local/bin:/usr/bin:/bin")
	}
	return c, layOut(c.pack, dir)
}

func layOut(pack, dir string) error {
	_, err := run(dir, "init", "-q", "-b", "main", ".")
	if err == nil {
		_, err = run(dir, "fetch", "-q", pack, "refs/packs/*:refs/packs/*")
	}
	if err == nil {
		_, err = run(dir, "reset", "-q", "--hard", "FETCH_HEAD")
	}
	return err
}

// Patch returns everything that changed since Unpack. It compares with the original pack, so it is
// right whatever the agent did with git meanwhile.
func (c *Copy) Patch() ([]byte, error) {
	clean, err := os.MkdirTemp("", "clean")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(clean)
	repo := filepath.Join(clean, "git")
	at := []string{"--git-dir", repo, "--work-tree", c.dir}
	for _, args := range [][]string{{"init", "-q", "--bare", repo}, {"--git-dir", repo, "fetch", "-q", c.pack, "refs/packs/*:refs/packs/*"},
		append(at, "read-tree", "FETCH_HEAD"), append(at, "add", "-A")} {
		if _, err := run(c.dir, args...); err != nil {
			return nil, err
		}
	}
	return run(c.dir, append(at, "diff", "--cached", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", "FETCH_HEAD")...)
}

// SaveEvery is how much work an agent can lose at most, if it is cut off.
const SaveEvery = 10 * time.Second

// Save sends every change so far, now and then, until stop is called. After stop it sends nothing
// more, except what changed since the last time if last is true.
func (c *Copy) Save(every time.Duration, send func(patch []byte)) (stop func(last bool)) {
	quit, done := make(chan bool, 1), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		var sent []byte
		for end := false; !end; {
			select {
			case last := <-quit:
				if !last {
					return
				}
				end = true
			case <-t.C:
			}
			// It can fail because a file goes away while we read it. The next time will do.
			if patch, err := c.Patch(); err == nil && len(patch) > 0 && len(patch) <= maxSave && !bytes.Equal(patch, sent) {
				sent = patch
				send(patch)
			}
		}
	}()
	return func(last bool) { quit <- last; <-done }
}

const maxSave = 8 << 20 // more than this is build results, and not worth sending again and again

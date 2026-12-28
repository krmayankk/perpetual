package project

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	_, err := run(dir, "init", "-q", "-b", "main", ".")
	if err == nil {
		_, err = run(dir, "fetch", "-q", c.pack, "refs/packs/*:refs/packs/*")
	}
	if err == nil {
		_, err = run(dir, "reset", "-q", "--hard", "FETCH_HEAD")
	}
	return c, err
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

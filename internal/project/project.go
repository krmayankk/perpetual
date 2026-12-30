// Package project keeps what the agents build: one git repository per goal, under the harness's home.
//
// Agents never touch it. They get a copy, and hand back a patch, which is applied inside git's own
// database. Nothing in their files is ever run here, and they are laid out on this computer only when
// the owner wants a copy to try.
package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Projects are kept under Dir.
type Projects struct{ dir string }

var ErrBadPatch = errors.New("the handed over changes cannot be used")

func Open(home string) *Projects {
	if full, err := filepath.Abs(home); err == nil { // git runs in other folders too
		home = full
	}
	return &Projects{filepath.Join(home, "projects")}
}

// Path is where the goal's repository is. Its main branch holds verified work only.
func (p *Projects) Path(goal int64) string { return filepath.Join(p.dir, fmt.Sprint(goal)+".git") }

// git runs one command in the goal's repository, with nobody's personal settings.
func (p *Projects) git(goal int64, in []byte, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", p.Path(goal), "-c", "gc.auto=0", "-c", "core.fsync=committed,loose-object"}, args...)...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=perpetual", "GIT_AUTHOR_EMAIL=perpetual@localhost", "GIT_COMMITTER_NAME=perpetual", "GIT_COMMITTER_EMAIL=perpetual@localhost"}, env...)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, err
}

func (p *Projects) line(goal int64, in []byte, env []string, args ...string) (string, error) {
	out, err := p.git(goal, in, env, args...)
	return strings.TrimSpace(string(out)), err
}

// Start returns the empty commit every project begins with, making the repository if needed. It
// is the same commit every time, so a crash halfway does no harm.
func (p *Projects) Start(goal int64) (string, error) {
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return "", err
	}
	if _, err := p.git(goal, nil, nil, "init", "-q", "--bare", "-b", "main"); err != nil {
		return "", err
	}
	tree, err := p.line(goal, nil, nil, "mktree")
	if err != nil {
		return "", err
	}
	date := "2026-01-01T00:00:00Z"
	return p.line(goal, []byte("Start\n"), []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "commit-tree", tree)
}

// Apply records a patch made against base, and returns the new commit.
func (p *Projects) Apply(goal int64, base string, patch []byte, message string) (string, error) {
	if len(bytes.TrimSpace(patch)) == 0 {
		return "", fmt.Errorf("%w: nothing was changed", ErrBadPatch)
	}
	dir, err := os.MkdirTemp("", "perpetual-index")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := p.git(goal, nil, index, "read-tree", base); err != nil {
		return "", err
	}
	if _, err := p.git(goal, patch, index, "apply", "--cached", "--whitespace=nowarn", "-"); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadPatch, err)
	}
	// Links could point at files outside the project, and nested repositories hide what they hold.
	files, err := p.git(goal, nil, index, "ls-files", "-s", "-z")
	if err != nil {
		return "", err
	}
	for _, f := range strings.Split(string(files), "\x00") {
		if strings.HasPrefix(f, "120000 ") || strings.HasPrefix(f, "160000 ") {
			_, name, _ := strings.Cut(f, "\t")
			return "", fmt.Errorf("%w: %q is a link or a nested repository, and only plain files are allowed", ErrBadPatch, name)
		}
	}
	tree, err := p.line(goal, nil, index, "write-tree")
	if err != nil {
		return "", err
	}
	return p.line(goal, []byte(message+"\n"), nil, "commit-tree", tree, "-p", base)
}

// Add returns a commit that adds files of our own to base. An existing file is replaced.
func (p *Projects) Add(goal int64, base string, files map[string][]byte, message string) (string, error) {
	dir, err := os.MkdirTemp("", "perpetual-index")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := p.git(goal, nil, index, "read-tree", base); err != nil {
		return "", err
	}
	for name, body := range files {
		blob, err := p.line(goal, body, nil, "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		if _, err := p.git(goal, nil, index, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+name); err != nil {
			return "", err
		}
	}
	tree, err := p.line(goal, nil, index, "write-tree")
	if err != nil {
		return "", err
	}
	return p.line(goal, []byte(message+"\n"), nil, "commit-tree", tree, "-p", base)
}

// Merge brings work up to date with head. If both changed the same lines it returns those files instead.
func (p *Projects) Merge(goal int64, head, work, message string) (commit string, conflicts []string, err error) {
	if base, err := p.line(goal, nil, nil, "merge-base", head, work); err != nil {
		return "", nil, err
	} else if base == head {
		return work, nil, nil // nothing has happened since
	}
	out, err := p.git(goal, nil, nil, "merge-tree", "--write-tree", "--name-only", "--no-messages", head, work)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", lines[1:], nil
	}
	if err != nil {
		return "", nil, err
	}
	commit, err = p.line(goal, []byte(message+"\n"), nil, "commit-tree", lines[0], "-p", head, "-p", work)
	return commit, nil, err
}

// Holds says whether any file of a commit contains the text, which it gives to git on no command line.
func (p *Projects) Holds(goal int64, commit, text string) (bool, error) {
	_, err := p.git(goal, []byte(text+"\n"), nil, "grep", "-a", "-q", "-F", "-f", "-", commit)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// Search lists the files of a commit that match any of the patterns.
func (p *Projects) Search(goal int64, commit string, patterns []string, where ...string) ([]string, error) {
	args := []string{"grep", "-a", "-l", "-z", "-E"}
	for _, x := range patterns {
		args = append(args, "-e", x)
	}
	out, err := p.git(goal, nil, nil, append(append(args, commit, "--"), where...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil
	}
	var files []string
	for _, f := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		files = append(files, strings.TrimPrefix(f, commit+":"))
	}
	return files, err
}

// Snapshot returns a commit with the files of another, without a folder, and with parent as its only
// history. If that would change nothing it returns parent.
func (p *Projects) Snapshot(goal int64, commit, parent, without, message, name, mail string) (string, error) {
	dir, err := os.MkdirTemp("", "perpetual-index")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := p.git(goal, nil, index, "read-tree", commit); err != nil {
		return "", err
	}
	drop, err := p.git(goal, nil, index, "ls-files", "-z", "--", without)
	if err != nil {
		return "", err
	}
	var gone bytes.Buffer
	for _, f := range bytes.Split(bytes.TrimSuffix(drop, []byte{0}), []byte{0}) {
		if len(f) > 0 {
			fmt.Fprintf(&gone, "0 %040d\t%s\x00", 0, f) // mode 0 takes a file out
		}
	}
	if _, err := p.git(goal, gone.Bytes(), index, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := p.line(goal, nil, index, "write-tree")
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree}
	if parent != "" {
		if old, err := p.line(goal, nil, nil, "rev-parse", parent+"^{tree}"); err != nil || old == tree {
			return parent, err
		}
		args = append(args, "-p", parent)
	}
	return p.line(goal, []byte(message+"\n"), []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + mail, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + mail}, args...)
}

// Push sends one commit to the main branch of a repository elsewhere. It does not force. The token
// goes through the environment, so that it is on no command line and in no file.
func (p *Projects) Push(ctx context.Context, goal int64, commit, address, token string) error {
	cmd := exec.CommandContext(ctx, "git", "--git-dir", p.Path(goal), "-c", "credential.helper=",
		"-c", `credential.helper=!f() { echo username=x-access-token; echo "password=$PERPETUAL_TOKEN"; }; f`,
		"push", "-q", address, commit+":refs/heads/main")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "PERPETUAL_TOKEN=" + token}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("could not push: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Pack writes a copy of the project at commit, for an agent to unpack.
func (p *Projects) Pack(goal int64, commit, file string) error {
	ref := "refs/packs/" + filepath.Base(file)
	if _, err := p.git(goal, nil, nil, "update-ref", ref, commit); err != nil {
		return err
	}
	defer p.git(goal, nil, nil, "update-ref", "-d", ref)
	_, err := p.git(goal, nil, nil, "bundle", "create", "-q", file, ref)
	return err
}

// Checkout lays the project at commit out in dir, which must not exist. Either all of it is there or nothing.
func (p *Projects) Checkout(goal int64, commit, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	making, err := os.MkdirTemp(filepath.Dir(dir), ".making-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(making)
	pack, files := filepath.Join(making, fmt.Sprintf("play-%d-%s", goal, filepath.Base(making)[1:])), filepath.Join(making, "files")
	if err := p.Pack(goal, commit, pack); err != nil {
		return err
	}
	if err := os.Mkdir(files, 0o700); err != nil {
		return err
	}
	if err := layOut(pack, files); err != nil {
		return err
	}
	return os.Rename(files, dir)
}

// Refresh brings a copy that Checkout made of commit old to a newer commit, if its owner changed nothing in it. Files that
// git ignores, such as a built program, stay.
//
// Programs in a sandbox can write to the copy, also to its .git. So git never runs with the copy's own settings here,
// which could make it start a program outside the sandbox.
func (p *Projects) Refresh(goal int64, old, commit, dir string) (done bool, err error) {
	if !onlyMain(filepath.Join(dir, ".git"), old) {
		return false, nil
	}
	making, err := os.MkdirTemp(filepath.Dir(dir), ".making-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(making)
	in := func(args ...string) ([]byte, error) {
		return p.git(goal, nil, []string{"GIT_INDEX_FILE=" + filepath.Join(making, "index")}, append([]string{"-C", dir, "--work-tree", dir}, args...)...)
	}
	if _, err := in("read-tree", old); err != nil {
		return false, err
	}
	in("update-index", "-q", "--refresh") // so that the next one only looks at files that may be different
	if _, err := in("diff-files", "--quiet"); err != nil {
		return false, nil // they are
	}
	if more, err := in("ls-files", "--others", "--exclude-standard"); err != nil || len(more) > 0 {
		return false, err
	}
	fresh := filepath.Join(making, "fresh")
	if err := p.Checkout(goal, commit, fresh); err != nil {
		return false, err
	}
	if _, err := in("read-tree", "-m", "-u", old, commit); err != nil {
		return false, nil // such as a new file where an ignored one is
	}
	if err := os.Rename(filepath.Join(dir, ".git"), filepath.Join(making, "was")); err != nil {
		return false, err
	}
	return true, os.Rename(filepath.Join(fresh, ".git"), filepath.Join(dir, ".git"))
}

// onlyMain says whether a repository holds nothing but the one commit it began with.
func onlyMain(git, commit string) bool {
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(git, name))
		return strings.TrimSpace(string(b))
	}
	heads, err := os.ReadDir(filepath.Join(git, "refs", "heads"))
	_, stash := os.Lstat(filepath.Join(git, "refs", "stash"))
	_, packed := os.Lstat(filepath.Join(git, "packed-refs"))
	return err == nil && len(heads) == 1 && read("HEAD") == "ref: refs/heads/main" && read("refs/heads/main") == commit &&
		errors.Is(stash, os.ErrNotExist) && errors.Is(packed, os.ErrNotExist)
}

// Publish points main at verified work, so that anyone can clone it.
func (p *Projects) Publish(goal int64, commit string) error {
	_, err := p.git(goal, nil, nil, "update-ref", "refs/heads/main", commit)
	return err
}

var isCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Files lists what the project holds at commit.
func (p *Projects) Files(goal int64, commit string) ([]string, error) {
	if !isCommit.MatchString(commit) {
		return nil, errors.New("not a commit")
	}
	out, err := p.git(goal, nil, nil, "ls-tree", "-r", "-z", "--name-only", commit)
	files := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(out) == 0 {
		files = []string{}
	}
	return files, err
}

// File returns one file at commit.
func (p *Projects) File(goal int64, commit, path string) ([]byte, error) {
	if !isCommit.MatchString(commit) {
		return nil, errors.New("not a commit")
	}
	return p.git(goal, nil, nil, "cat-file", "blob", commit+":"+path)
}

// Change says how much of one file a commit changed.
type Change struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
}

// Changes lists the files a commit changed.
func (p *Projects) Changes(goal int64, commit string) (out []Change, err error) {
	raw, err := p.git(goal, nil, nil, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--numstat", "-z", commit+"^1", commit)
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		if f := strings.SplitN(line, "\t", 3); len(f) == 3 {
			c := Change{Path: f[2]}
			c.Added, _ = strconv.Atoi(f[0]) // "-" if it is not text
			c.Removed, _ = strconv.Atoi(f[1])
			out = append(out, c)
		}
	}
	return out, err
}

// Diff shows what commit changed.
func (p *Projects) Diff(goal int64, commit string) ([]byte, error) {
	if !isCommit.MatchString(commit) {
		return nil, errors.New("not a commit")
	}
	return p.git(goal, nil, nil, "diff", "--no-ext-diff", "--no-textconv", "--stat", "--patch", commit+"^1", commit)
}

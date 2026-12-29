// Package publish puts a finished project on GitHub when its owner presses the button. Agents have
// no way to start it. It uses the owner's own gh login, which never comes near a sandbox.
package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/krmayankk/perpetual/internal/fetch"
	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/store"
)

// GitHub publishes projects through the gh command.
type GitHub struct {
	Store    *store.Store
	Projects *project.Projects
	URL      string // where repositories are, https://github.com unless testing
	mu       sync.Mutex
}

// Offer is what the owner sees before deciding.
type Offer struct {
	Accounts []string           `json:"accounts"`
	Files    []string           `json:"files"`
	LeftOut  []string           `json:"left_out"`
	Secrets  []string           `json:"secrets"` // files that seem to hold one, which stops everything
	Actions  bool               `json:"actions"` // holds workflows that GitHub would run
	Already  *store.Publication `json:"already"`
	Problem  string             `json:"problem"`
}

var (
	account = regexp.MustCompile(`Logged in to github\.com account ([A-Za-z0-9-]+)`)
	legal   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// What well-known secrets look like, for git grep.
var secrets = []string{`sk-ant-[a-z0-9]+-[A-Za-z0-9_-]{20}`, `sk-(proj-)?[A-Za-z0-9_-]{40}`, `gh[pousr]_[A-Za-z0-9]{36}`, `github_pat_[A-Za-z0-9_]{50}`,
	`(AKIA|ASIA)[A-Z0-9]{16}`, `AIza[A-Za-z0-9_-]{35}`, `xox[abprs]-[A-Za-z0-9-]{20}`, `-----BEGIN [A-Z ]*PRIVATE KEY-----`}

func gh(ctx context.Context, token string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	if token != "" {
		cmd.Env = append(cmd.Env, "GH_TOKEN="+token)
	}
	var out, problem bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("publishing needs GitHub's gh command, signed in")
		}
		return "", fmt.Errorf("gh %s: %s", strings.Join(args[:min(2, len(args))], " "), strings.TrimSpace(problem.String()+out.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func accounts(ctx context.Context) (names []string, err error) {
	text, err := gh(ctx, "", "auth", "status")
	if err != nil {
		text = err.Error() // it also fails when one of several accounts has a problem
	}
	for _, m := range account.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	if len(names) > 0 {
		return names, nil
	}
	if err == nil {
		err = errors.New("gh is not signed in to GitHub")
	}
	return nil, err
}

// Look says what would be published. It changes nothing.
func (g *GitHub) Look(ctx context.Context, goal int64) (*Offer, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	o := &Offer{Accounts: []string{}, Files: []string{}, LeftOut: []string{}, Secrets: []string{}}
	heads, err := g.Store.Heads()
	if err != nil || heads[goal] == "" {
		return nil, errors.Join(err, fmt.Errorf("%w: nothing has passed its checks yet", store.ErrGone))
	}
	files, err := g.Projects.Files(goal, heads[goal])
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if strings.HasPrefix(f, fetch.Folder+"/") {
			o.LeftOut = append(o.LeftOut, f)
			continue
		}
		o.Files = append(o.Files, f)
		o.Actions = o.Actions || strings.HasPrefix(f, ".github/workflows/")
	}
	found, err := g.Projects.Search(goal, heads[goal], secrets)
	if err != nil {
		return nil, err
	}
	for _, f := range found {
		if !strings.HasPrefix(f, fetch.Folder+"/") {
			o.Secrets = append(o.Secrets, f)
		}
	}
	if o.Already, err = g.Store.Publication(goal); err != nil {
		return nil, err
	}
	switch names, err := accounts(ctx); {
	case len(o.Files) == 0:
		o.Problem = "nothing has passed its checks yet"
	case len(o.Secrets) > 0:
		o.Problem = "something in " + strings.Join(o.Secrets, ", ") + " looks like a password or key"
	case err != nil:
		o.Problem = err.Error()
	default:
		o.Accounts = names
	}
	return o, nil
}

// Publish creates the repository the first time, and pushes what has passed its checks. It never
// overwrites: GitHub refuses a push that would drop anything. report adds how it was built.
func (g *GitHub) Publish(ctx context.Context, goal int64, who, name string, private, report bool) error {
	if !g.mu.TryLock() {
		return fmt.Errorf("%w: something is being published already", store.ErrInvalid)
	}
	defer g.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	o, err := g.Look(ctx, goal)
	if err != nil {
		return err
	}
	if o.Problem != "" {
		return fmt.Errorf("%w: %s", store.ErrInvalid, o.Problem)
	}
	before, was := "", ""
	if p := o.Already; p != nil { // where and how was settled the first time
		who, name, _ = strings.Cut(p.Repo, "/")
		private, before, was = p.Private, p.Pushed, p.Head
	}
	if !slices.Contains(o.Accounts, who) {
		return fmt.Errorf("%w: gh is not signed in as %q", store.ErrInvalid, who)
	}
	if !legal.MatchString(name) || strings.Trim(name, ".") == "" || strings.HasSuffix(name, ".git") {
		return fmt.Errorf("%w: a repository name has letters, digits, dots, dashes and underscores only", store.ErrInvalid)
	}
	token, err := gh(ctx, "", "auth", "token", "--hostname", "github.com", "--user", who)
	if err != nil {
		return err
	}
	repo := who + "/" + name
	if o.Already == nil {
		if err := create(ctx, token, repo, private); err != nil {
			return err
		}
	}
	// GitHub's own address for the account, so that no real one becomes public.
	mail, err := gh(ctx, token, "api", "user", "-q", `"\(.id)+\(.login)@users.noreply.github.com"`)
	if err != nil {
		return err
	}
	heads, err := g.Store.Heads()
	if err != nil {
		return err
	}
	head := heads[goal]
	if found, err := g.Projects.Search(goal, head, secrets, ":(exclude)"+fetch.Folder); err != nil || len(found) > 0 { // it may have moved since we looked
		return errors.Join(err, fmt.Errorf("%w: something looks like a password or key", store.ErrInvalid))
	}
	from := head
	if report {
		if from, err = g.withReport(goal, head); err != nil {
			return err
		}
	}
	// One new commit each time, holding the files and no history: earlier versions have not been looked
	// at, and web pages that were saved for research are not ours to publish.
	pushed, err := g.Projects.Snapshot(goal, from, before, fetch.Folder, "Publish verified work", who, mail)
	if err != nil {
		return err
	}
	if err := g.Store.Published(goal, store.Publication{Repo: repo, Private: private, Head: was, Pushed: pushed}, false); err != nil {
		return err
	}
	base := g.URL
	if base == "" {
		base = "https://github.com"
	}
	if err := g.Projects.Push(ctx, goal, pushed, base+"/"+repo+".git", token); err != nil {
		return err
	}
	return g.Store.Published(goal, store.Publication{Repo: repo, Private: private, Head: head, Pushed: pushed}, true)
}

// withReport returns head with the report added, and a line in the README that points to it.
func (g *GitHub) withReport(goal int64, head string) (string, error) {
	files, err := g.Projects.Files(goal, head)
	if err != nil {
		return "", err
	}
	text, err := Report(g.Store, goal, files)
	if err != nil {
		return "", err
	}
	add := map[string][]byte{ReportFile: []byte(text)}
	if slices.Contains(files, "README.md") {
		readme, err := g.Projects.File(goal, head, "README.md")
		if err != nil {
			return "", err
		}
		if !bytes.Contains(readme, []byte(ReportFile)) {
			add["README.md"] = append(bytes.TrimRight(readme, "\n"), "\n\n## How it was built\n\nBy AI agents, in checked steps. ["+ReportFile+"]("+ReportFile+") has the time, the cost, what went wrong and what is uncertain.\n"...)
		}
	}
	return g.Projects.Add(goal, head, add, "Add the report")
}

// create makes the repository. One that exists is used only if it is empty and as private as asked
// for, which is what a crash of ours leaves behind.
func create(ctx context.Context, token, repo string, private bool) error {
	kind := "--public"
	if private {
		kind = "--private"
	}
	_, err := gh(ctx, token, "repo", "create", repo, kind)
	if err == nil {
		return nil
	}
	is, look := gh(ctx, token, "api", "repos/"+repo, "-q", ".private")
	if look != nil {
		return err
	}
	branches, look := gh(ctx, token, "api", "repos/"+repo+"/branches", "-q", "length")
	if look != nil {
		return look
	}
	if is != fmt.Sprint(private) || branches != "0" {
		return fmt.Errorf("%w: %s exists already, so choose another name", store.ErrInvalid, repo)
	}
	return nil
}

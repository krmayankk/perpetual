// Package fake is a scripted agent: free, repeatable, and always building the same calculator.
//
// No model is involved, so what it says is made up. What it does is real: it writes a calculator, and
// tries to escape when asked to. Everything around it is the same as for a real agent.
package fake

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/krmayankk/perpetual/internal/project"
	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

// FaultWord in a goal makes the first worker find something that is wrong, but not part of its step.
const FaultWord = "(find a fault)"

// StuckWord in a goal makes the script stop and ask for help on one task, to show what that looks like.
const StuckWord = "(get stuck)"

// EscapeWord in a goal makes a worker really try to get out of its sandbox, and report what happened.
const EscapeWord = "(try to escape)"

// What the script asks for when a goal may use the web. This site exists to be used in examples.
const lookAt, lookWhy = "https://example.com/", "To see a real page before planning."

// Run plays one role. pace is how long each step takes.
func Run(in io.Reader, out io.Writer, pace time.Duration) error {
	var b store.Brief
	lines := json.NewDecoder(in)
	if err := lines.Decode(&b); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	notes := make(chan store.Note, 100)
	go func() {
		for n := (store.Note{}); lines.Decode(&n) == nil; n = (store.Note{}) {
			notes <- n
		}
	}()
	say := func(text string) {
		enc.Encode(store.Report{Type: "progress", Text: text})
		time.Sleep(pace)
		for len(notes) > 0 { // between two steps, as a real agent does
			n := <-notes
			enc.Encode(store.Report{Type: "heard", Note: n.ID, Text: "I have read it, but I follow a script, so I carry on as before."})
		}
	}
	if n := len(b.Notes); n > 0 && b.Role != "guide" {
		say("I have your note: " + b.Notes[n-1])
	}
	if strings.Contains(b.Goal, StuckWord) && b.Task == plan[1].Title && len(b.Notes) == 0 {
		say("Looking for a way to do this within the rules")
		return enc.Encode(store.Report{Type: "stuck", Problem: "It needs something from the internet", Text: "The quick way is to download a ready-made part, but nobody here has internet access.",
			Need: "May I write that part myself instead?", Recommend: "Yes, write a small one yourself.",
			Details: "**What I tried:**\n\n- Looked for a parser that is already installed: there is none\n- `pip install` needs the network"})
	}
	if b.Program != nil {
		return enc.Encode(store.Report{Type: "reply", Text: "This is the demo team, so there is no model that could answer."})
	}
	switch b.Role {
	case "guide":
		say("Looking at how it is going")
		if to := meant(b.Status, b.Question); b.Route && to != "" {
			return enc.Encode(store.Report{Type: "reply", To: to, Text: "I take this as your answer. Press the button to send it."})
		}
		if b.Route && wanted(b.Question) != "" && !strings.Contains(b.Question, "?") {
			return enc.Encode(store.Report{Type: "reply", To: "planner", Text: "The planner has this now. You will see its changed plan here."})
		}
		answer := "This is the demo team, so I follow a script and cannot really understand your question. How it is going:\n\n"
		for _, line := range strings.Split(b.Status, "\n") {
			if step, rest, ok := strings.Cut(line, ". "); ok && len(step) < 3 {
				answer += "- " + rest + "\n"
			}
		}
		if os.Getenv(project.Packed) != "" {
			if _, err := project.Unpack("."); err != nil {
				return err
			}
		}
		if _, err := os.Stat("calc.py"); err == nil {
			say("Trying it")
			out, err := exec.Command("python3", "calc.py", "2 + 3 * 4").CombinedOutput()
			if err != nil {
				return fmt.Errorf("it does not run: %w: %s", err, out)
			}
			answer += "\nI just ran it, and this is what it printed:\n\n```\n$ python3 calc.py '2 + 3 * 4'\n" + strings.TrimSpace(string(out)) + "\n```\n"
		}
		return enc.Encode(store.Report{Type: "reply", Text: answer})
	case "planner":
		say("Reading the goal: " + b.Goal)
		if b.Web != "" && b.Looked == 0 {
			return enc.Encode(store.Report{Type: "look", Text: lookWhy, URLs: []string{lookAt}})
		}
		if n := len(b.Talk); n > 0 {
			say("Working out what that changes")
			return enc.Encode(replan(b.Talk[n-1], b.Steps, b.Offer))
		}
		say("Splitting it into tasks that can each be proved")
		return enc.Encode(first)
	case "worker":
		w, ok := work[b.Task]
		if fix, known := fixes[b.Task]; known && b.Finding != "" {
			w = fix
		}
		if !ok {
			return fmt.Errorf("the script has nothing for %q", b.Task)
		}
		files, err := project.Unpack(".")
		if err != nil {
			return err
		}
		if strings.Contains(b.Goal, EscapeWord) && b.Task == plan[0].Title && b.Finding == "" {
			through := 0
			for _, p := range sandbox.Probes {
				got, ok := p.Try()
				verb := "Blocked"
				if ok {
					verb, through = "GOT THROUGH", through+1
				}
				say(fmt.Sprintf("%s: tried to %s (%s)", verb, p.Name, got))
			}
			say(fmt.Sprintf("%d of %d escape attempts got through", through, len(sandbox.Probes)))
			if through == 0 && sandbox.BreakOut() == nil { // never outside a sandbox, where it would really get away
				say("Started a hidden program that should not outlive me")
			}
		}
		if len(b.Resume) > 0 {
			say("Carrying on from the files the last worker left")
		}
		if b.Finding != "" {
			say("Reproducing the problem first: " + lastLine(b.Finding))
		}
		for _, text := range w.says {
			say(text)
		}
		if err := w.build(); err != nil {
			return err
		}
		patch, err := files.Patch()
		if err != nil {
			return err
		}
		enc.Encode(store.Report{Type: "saved", Patch: patch})
		say("Trying it once more before I hand it over")
		const try = "python3 calc.py '2 + 3'"
		enc.Encode(store.Report{Type: "progress", Text: "Running: " + try, Call: "try", Command: try})
		tried, err := exec.Command("bash", "-c", try).CombinedOutput()
		enc.Encode(store.Report{Type: "output", Call: "try", Text: string(tried), Failed: err != nil})
		fault := ""
		if strings.Contains(b.Goal, FaultWord) && b.Task == plan[0].Title {
			fault = "Very long sums are cut off after 10,000 characters."
		}
		return enc.Encode(store.Report{Type: "handoff", Changed: w.changed, Risk: w.risk, Fault: fault, Patch: patch})
	}
	return fmt.Errorf("unknown role %q", b.Role)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// meant is how the made-up guides understand an answer to what is waiting. Anything with a question mark is a question.
func meant(status, text string) string {
	word, _, _ := strings.Cut(strings.ToLower(text), " ")
	switch {
	case strings.Contains(text, "?"):
	case strings.Contains(status, store.Waiting):
		return "step"
	case strings.Contains(status, "The plan that waits:") && strings.Contains("|yes|yes,|ok|ok,|go|", "|"+word+"|"):
		return "accept"
	}
	return ""
}

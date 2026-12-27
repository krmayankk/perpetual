// Package fake is a scripted agent: free, repeatable, and always building the same calculator.
//
// Its words and results are made up, except for the escape attempts, which are real. The process,
// the brief it reads, the reports it sends and the way the controller treats it are the same as
// for a real agent.
package fake

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

var plan = []store.Draft{
	{Key: "sums", Title: "Read a sum and work it out", Proof: "2 + 3 * 4 gives 14"},
	{Key: "brackets", Title: "Handle brackets", Proof: "(2 + 3) * 4 gives 20", After: []string{"sums"}},
	{Key: "negatives", Title: "Handle negative numbers", Proof: "-5 + 2 gives -3, and 2 * -3 gives -6", After: []string{"sums"}},
	{Key: "errors", Title: "Explain bad input", Proof: "2 + gives a clear message, not a crash", After: []string{"brackets", "negatives"}},
}

var work = map[string][2][]string{ // steps, then what changed and what is still risky
	plan[0].Title: {{"Splitting the text into numbers and signs", "Making * and / go before + and -"}, {"Added the calculator", "Brackets are not handled yet"}},
	plan[1].Title: {{"Treating a bracket as a sum inside a sum", "Trying brackets inside brackets"}, {"The calculator accepts brackets", "A missing bracket gives a confusing error"}},
	plan[2].Title: {{"Allowing a minus sign at the start of a sum"}, {"A sum may start with a minus sign", "I did not try a minus sign after * or /"}},
	plan[3].Title: {{"Collecting ways to get it wrong", "Writing a message for each"}, {"Bad input gets a message that says where it went wrong", "Messages are in English only"}},
}

// StuckWord in a goal makes the script stop and ask for help on one task, to show what that looks like.
const StuckWord = "(get stuck)"

// EscapeWord in a goal makes a worker really try to get out of its sandbox, and report what happened.
const EscapeWord = "(try to escape)"

// Run plays one role. pace is how long each step takes.
func Run(in io.Reader, out io.Writer, pace time.Duration) error {
	var b store.Brief
	if err := json.NewDecoder(in).Decode(&b); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	say := func(text string) {
		enc.Encode(store.Report{Type: "progress", Text: text})
		time.Sleep(pace)
	}
	if n := len(b.Notes); n > 0 {
		say("I have your note: " + b.Notes[n-1])
	}
	if strings.Contains(b.Goal, StuckWord) && b.Task == plan[1].Title && len(b.Notes) == 0 {
		say("Looking for a way to do this within the rules")
		return enc.Encode(store.Report{Type: "stuck", Text: "The quick way is to download a parser, but I have no network access and should not work around that.",
			Need: "May I write a small parser myself instead?"})
	}
	switch b.Role {
	case "planner":
		say("Reading the goal: " + b.Goal)
		say("Splitting it into tasks that can each be proved")
		return enc.Encode(store.Report{Type: "plan", Text: "Two tasks can be done side by side after the first.", Tasks: plan})
	case "worker":
		w, ok := work[b.Task]
		if !ok {
			return fmt.Errorf("the script has nothing for %q", b.Task)
		}
		steps, result := w[0], w[1]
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
		if b.Finding != "" {
			say("Reproducing the problem first: " + strings.TrimSpace(b.Finding))
			steps = []string{"Allowing a minus sign wherever a number can start"}
			result = []string{"A minus sign now works before any number", "None that I know of"}
		}
		for _, s := range steps {
			say(s)
		}
		return enc.Encode(store.Report{Type: "handoff", Changed: result[0], Risk: result[1]})
	case "verifier":
		say("Checking the work without seeing how it was done")
		var checks []store.Check
		for _, p := range strings.Split(b.Proof, ", and ") {
			checks = append(checks, store.Check{Name: p, OK: true, Output: "as expected"})
		}
		if b.Task == plan[2].Title && b.Attempt == 1 {
			checks[1].OK, checks[1].Output = false, "crashed: expected a number, found -"
		}
		say("Comparing the answers")
		pass := true
		for _, c := range checks {
			pass = pass && c.OK
		}
		return enc.Encode(store.Report{Type: "verdict", Pass: pass, Checks: checks})
	}
	return fmt.Errorf("unknown role %q", b.Role)
}

package publish

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/krmayankk/perpetual/internal/store"
)

// ReportFile is where the report goes in a published project.
const ReportFile = "HOW-IT-WAS-BUILT.md"

type step struct {
	title, plain, risk string
	checks             []store.Command
	micros             int64
	runs               int
	took               time.Duration
	done, dropped      bool
}

// Report tells how a goal was built, in Markdown. Every number is counted from the record. It leaves out
// what the owner wrote, which was not written for everyone, and says so where an agent is quoted.
// files is what the project holds, to point to other reports. The same record always gives the same report.
func Report(s *store.Store, goal int64, files []string) (string, error) {
	var (
		about                       store.About
		reasons                     string
		plans                       = map[string]*store.About{} // by event, until one is accepted
		rounds                      int
		steps                       = map[int64]*step{}
		order                       []int64
		skip                        = map[int64]bool{} // tasks that only answered a question
		started                     = map[int64]store.Event{}
		spans                       [][2]time.Time
		begin, end                  time.Time
		models, trouble             []string
		calls, answers, micros      int64
		input, output, cached, kept int64
		runs                        int
	)
	at := func(e store.Event) time.Time { t, _ := time.Parse(time.RFC3339, e.At); return t }
	use := func(plan string) {
		if a := plans[plan]; a != nil {
			about = *a
		}
	}
	for after := int64(0); ; {
		events, err := s.Events(after, 1000)
		if err != nil {
			return "", err
		}
		if len(events) == 0 {
			break
		}
		after = events[len(events)-1].Seq
		for _, e := range events {
			if e.Goal != goal {
				continue
			}
			var b struct {
				Kind, Title, Plain, Text, Why, Problem, Risk, State, Model, Plan string
				Checks                                                           json.RawMessage
				About                                                            *store.About
				Brief                                                            struct{ Role string }
				Input, Output, Micros                                            int64
				CacheRead                                                        int64 `json:"cache_read"`
				CacheWrite                                                       int64 `json:"cache_write"`
			}
			if err := json.Unmarshal(e.Body, &b); err != nil {
				return "", err
			}
			if e.Type == "task.added" && b.Kind == "ask" {
				skip[e.Task] = true
			}
			if skip[e.Task] {
				continue
			}
			t := steps[e.Task]
			switch e.Type {
			case "goal.added":
				begin = at(e)
			case "goal.reopened": // the time it lay finished does not count
				begin = begin.Add(at(e).Sub(end))
			case "goal.achieved", "goal.stopped":
				end = at(e)
				for _, t := range steps {
					t.dropped = t.dropped || b.State == "achieved" && !t.done // the change was stopped, not the project
				}
			case "revise":
				if e.Actor == "human" {
					rounds++
				}
			case "task.changed":
				if t != nil {
					t.title, t.plain, t.checks = b.Title, b.Plain, nil
					json.Unmarshal(b.Checks, &t.checks)
				}
			case "task.dropped":
				if t != nil {
					t.dropped = true
				}
			case "plan.accepted":
				use(b.Plan)
			case "task.added":
				if b.Kind == "work" {
					use(e.Cause) // it counted at once in older data
					t = &step{title: b.Title, plain: b.Plain}
					json.Unmarshal(b.Checks, &t.checks)
					steps[e.Task], order = t, append(order, e.Task)
				}
			case "plan":
				plans[e.ID] = b.About
				if reasons == "" { // later ones only say what they changed
					reasons = b.Text
				}
			case "run.started":
				started[e.Run] = e
				runs++
				if t != nil && b.Brief.Role == "worker" {
					t.runs++
				}
			case "run.ended":
				from := at(started[e.Run])
				spans = append(spans, [2]time.Time{from, at(e)})
				if t != nil {
					t.took += at(e).Sub(from)
				}
			case "model.called":
				calls, micros = calls+1, micros+b.Micros
				input, output, cached, kept = input+b.Input, output+b.Output, cached+b.CacheRead, kept+b.CacheWrite
				if !slices.Contains(models, b.Model) {
					models = append(models, b.Model)
				}
				if t != nil {
					t.micros += b.Micros
				}
			case "handoff":
				if t != nil {
					t.risk = b.Risk
				}
			case "task.verified":
				if t != nil {
					t.done = true
				}
			case "answer":
				answers++
			case "task.returned", "task.blocked":
				what := "The plan"
				if i := slices.Index(order, e.Task); i >= 0 {
					what = fmt.Sprintf("Step %d", i+1)
				}
				if b.Problem == "" {
					b.Problem = b.Why
				}
				did := "was started again"
				if e.Type == "task.blocked" {
					did = "stopped to ask the owner"
				}
				if strings.Contains(string(e.Body), store.ErrBudget.Error()) {
					b.Problem = "the budget was used up"
				}
				if l := fmt.Sprintf("- %s %s: %s", what, did, plain(short(b.Problem))); !slices.Contains(trouble, l) {
					trouble = append(trouble, l)
				}
			}
			if end.IsZero() || at(e).After(end) && len(order) > 0 && e.Type == "run.ended" {
				end = at(e)
			}
		}
	}
	if len(order) == 0 {
		return "", fmt.Errorf("%w: there is no plan yet", store.ErrGone)
	}
	done, first, wanted := 0, 0, 0
	for _, t := range steps {
		if !t.dropped {
			wanted++
		}
		if t.done {
			done++
			if t.runs == 1 {
				first++
			}
		}
	}
	var o strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&o, format+"\n", a...) }
	p("# How this was built\n")
	p("AI agents built this with [perpetual](https://github.com/krmayankk/perpetual). A person set the goal and answered when an agent asked. " +
		"One agent planned the steps and wrote a check for each. Others did the work. Plain code, not an agent, ran every check on a fresh copy and decided what passed.\n")
	p("All numbers here are counted from the record of the run. Texts marked as quoted were written by an agent.\n")
	if about.What != "" {
		p("## What it is\n\n> %s\n>\n> %s\n\nQuoted from the plan.\n", plain(line(about.What)), plain(line(about.Helps)))
	}
	var also []string
	for _, f := range files {
		if strings.HasSuffix(f, ".md") && !strings.Contains(f, "/") && f != ReportFile {
			also = append(also, fmt.Sprintf("[%s](%s)", f, f))
		}
	}
	if len(also) > 0 {
		p("More about the result itself: %s.\n", strings.Join(also, ", "))
	}
	working := busy(spans)
	p("## In numbers\n\n| | |\n| --- | --- |")
	p("| Steps that passed their checks | %d of %d |", done, wanted)
	p("| Of those, by the first worker that tried | %d |", first)
	p("| Time with at least one agent at work | %s |", span(working))
	p("| Time from start to finish | %s |", span(end.Sub(begin)))
	p("| Agent runs, with planning and checking | %d |", runs)
	p("| Times a person had to answer | %d |", answers)
	if rounds > 0 {
		p("| Messages about the plan from that person | %d |", rounds)
	}
	p("| Cost at the provider's list prices | $%.2f |", float64(micros)/1e6)
	p("| Model | %s |", strings.Join(models, ", "))
	p("| Model calls | %s |", count(calls))
	p("| Tokens written by the model | %s |", count(output))
	p("| Tokens read, new | %s |", count(input+kept))
	p("| Tokens read again from the cache | %s |\n", count(cached))
	p("## Why it was built this way\n\n%s\n\nQuoted from the plan.\n", quote(reasons))
	p("## Steps\n\nWork time adds up building and checking, also when they ran side by side.\n\n| | Step | Workers it took | Work time | Cost | |\n| --- | --- | --- | --- | --- | --- |")
	for i, id := range order {
		t, state := steps[id], "not finished"
		if t.done {
			state = "passed"
		} else if t.dropped {
			state = "left out on the way"
		}
		p("| %d | %s | %d | %s | $%.2f | %s |", i+1, cell(t.title), t.runs, span(t.took), float64(t.micros)/1e6, state)
	}
	p("\n## What went wrong on the way\n")
	if len(trouble) == 0 {
		p("Nothing was sent back or had to be asked.\n")
	} else {
		p("%s\n", strings.Join(trouble, "\n"))
	}
	p("## What was checked\n\nEach check is a command that had to succeed on a fresh copy. The checks of earlier steps ran again after every later step.\n")
	for i, id := range order {
		if steps[id].dropped {
			continue
		}
		for _, c := range steps[id].checks {
			p("- Step %d: %s", i+1, plain(line(c.Name)))
		}
	}
	p("\n## What is not certain\n\nWhat the worker of each step said it did not check, or was unsure about, when it handed over. Quoted. Later steps may have changed some of it.\n")
	for i, id := range order {
		if r := steps[id].risk; r != "" {
			p("**Step %d**\n\n%s\n", i+1, quote(r))
		}
	}
	return strings.TrimRight(o.String(), "\n") + "\n", nil
}

// busy is how long at least one of the spans was going on.
func busy(spans [][2]time.Time) (sum time.Duration) {
	slices.SortFunc(spans, func(a, b [2]time.Time) int { return a[0].Compare(b[0]) })
	var until time.Time
	for _, s := range spans {
		if s[0].Before(until) {
			s[0] = until
		}
		if s[1].After(s[0]) {
			sum, until = sum+s[1].Sub(s[0]), s[1]
		}
	}
	return sum
}

func span(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if m := int(d.Round(time.Minute).Minutes()); m >= 60 {
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	} else {
		return fmt.Sprintf("%d min", m)
	}
}

func count(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func line(s string) string { return strings.Join(strings.Fields(s), " ") }

func cell(s string) string { return strings.ReplaceAll(plain(line(s)), "|", `\|`) }

// plain keeps tags that an agent wrote about from being taken for HTML. Code is shown as it is anyway.
func plain(s string) string {
	parts := strings.Split(s, "`")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = strings.ReplaceAll(parts[i], "<", "&lt;")
	}
	return strings.Join(parts, "`")
}

// short is enough of a text to know what it is about.
func short(s string) string {
	s = line(s)
	if r := []rune(s); len(r) > 240 {
		s = string(r[:240]) + "…"
	}
	return s
}

func quote(s string) string {
	return "> " + strings.ReplaceAll(plain(strings.TrimSpace(s)), "\n", "\n> ")
}

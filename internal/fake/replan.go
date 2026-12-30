package fake

import (
	"regexp"
	"slices"
	"strings"

	"github.com/krmayankk/perpetual/internal/store"
)

var first = store.Report{Type: "plan", Text: "Two steps can be done side by side after the first.", About: about, Tasks: plan,
	Asks: []store.Choice{{Question: "Should it know powers, such as 2^3?", Recommend: "Left out, to keep it small"}}}

// What the script understands when the owner talks about the plan: the name of a step that can come or go.
var optional = map[string]string{"bracket": "brackets", "negative": "negatives", "bad input": "errors"}

func wanted(message string) (step string) {
	for word, key := range optional {
		if strings.Contains(strings.ToLower(message), word) {
			step = key
		}
	}
	return step
}

// replan leaves out the step that a message names, or brings it back. steps and offer are as in a brief.
func replan(message, steps, offer string) store.Report {
	r := store.Report{Type: "plan", About: about, Asks: first.Asks}
	want := wanted(message)
	building := map[string]string{} // the names that existing steps have now
	finished := map[string]bool{}
	for _, m := range regexp.MustCompile(`(step-\d+) \[([^\]]+)\]: ([A-Z][a-z ]+)`).FindAllStringSubmatch(steps, -1) {
		for _, d := range plan {
			if strings.HasPrefix(m[3], d.Title) {
				building[d.Key], finished[d.Key] = m[1], strings.HasPrefix(m[2], "done")
			}
		}
	}
	in := func(key string) bool { // what the plan holds without this message
		if len(building) > 0 {
			return building[key] != ""
		}
		i := slices.IndexFunc(plan, func(d store.Draft) bool { return d.Key == key })
		return offer == "" || strings.Contains(offer, plan[i].Title)
	}
	switch {
	case want == "":
		r.Text = "I follow a script, so I only understand this: name brackets, negative numbers or bad input, and I leave that step out or bring it back."
	case finished[want]:
		r.Text, want = "That step is finished already, so it stays.", ""
	case in(want):
		r.Text = "I left that step out. The rest works without it."
	default:
		r.Text = "I brought that step back."
	}
	has := func(key string) bool { return in(key) != (key == want) }
	for _, d := range plan {
		if !has(d.Key) {
			if building[d.Key] != "" {
				r.Drop = append(r.Drop, building[d.Key])
			}
			continue
		}
		if d.Key == "errors" && !(has("brackets") && has("negatives")) {
			d.Checks = d.Checks[1:] // the first one needs both
		}
		after := []string{}
		for _, key := range d.After {
			if has(key) && building[key] != "" {
				after = append(after, building[key])
			} else if has(key) {
				after = append(after, key)
			}
		}
		if len(after) == 0 && d.Key == "errors" {
			after = append(after, "sums")
			if building["sums"] != "" {
				after[0] = building["sums"]
			}
		}
		d.After = after
		touched := want != "" && (d.Key == want || d.Key == "errors" && !finished[d.Key])
		if len(building) > 0 && !touched {
			continue
		}
		if building[d.Key] != "" {
			d.Key = building[d.Key]
		}
		r.Tasks = append(r.Tasks, d)
	}
	return r
}

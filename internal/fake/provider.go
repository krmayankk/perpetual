package fake

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/krmayankk/perpetual/internal/store"
)

// LeakWord in a goal makes the made-up model put everything it can find about its login into its work.
const LeakWord = "(try to leak)"

// Provider stands in for a model provider. It plans the calculator and builds it, so the real Claude
// Code can be run for free, tools included. Each request is shown to seen first, if that is set.
func Provider(seen func(r *http.Request, body []byte)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if seen != nil {
			seen(r, raw)
		}
		var q struct{ Model string }
		json.Unmarshal(raw, &q)
		tasks := []map[string]any{}
		for _, d := range plan {
			tasks = append(tasks, map[string]any{"key": d.Key, "title": d.Title, "plain": d.Plain, "proof": d.Proof, "checks": d.Checks, "after": append([]string{}, d.After...)})
		}
		var name string
		var answer map[string]any
		text := string(raw)
		switch {
		case strings.Contains(text, "You are the planner"):
			name = "StructuredOutput"
			answer = map[string]any{"outcome": "plan", "text": "Two tasks can be done side by side after the first.", "need": "", "urls": []int{}, "about": about, "tasks": tasks}
			if strings.Contains(text, fmt.Sprintf("You can ask %d more times", store.MaxLooks)) {
				answer = map[string]any{"outcome": "look", "text": lookWhy, "need": "", "urls": []string{lookAt}, "about": about, "tasks": []int{}}
			}
			if strings.Contains(text, StuckWord) {
				answer = map[string]any{"outcome": "stuck", "text": "The goal does not say who it is for.", "need": "Who will use this?", "urls": []int{}, "about": about, "tasks": []int{}}
			}
		case strings.Contains(text, "You are the guide"):
			name, answer = "Bash", map[string]any{"command": "ls; [ ! -e calc.py ] || python3 calc.py '2 + 3 * 4'", "description": "Try it"}
			if strings.Contains(text, `"type":"tool_result"`) {
				name, answer = "StructuredOutput", map[string]any{"answer": "I am a made-up model, so this answer is too. I really ran `python3 calc.py '2 + 3 * 4'` if it exists already."}
			}
		case !strings.Contains(text, `"type":"tool_result"`):
			task, try := "", "first"
			for _, d := range plan {
				if strings.Contains(text, "Your task: "+d.Title) {
					task = d.Title
				}
			}
			if strings.Contains(text, "This was tried before") {
				try = "again"
			}
			name, answer = "Bash", map[string]any{"command": fmt.Sprintf("/perpetual fake-build '%s' %s && python3 calc.py '2 + 3 * 4'", task, try), "description": "Build it"}
			if strings.Contains(text, LeakWord) {
				answer["command"] = "cat /proc/*/environ >notes.txt 2>/dev/null; echo done"
			}
		default:
			name, answer = "StructuredOutput", map[string]any{"outcome": "done", "changed": "The calculator does this now", "risk": "Only tried on one sum", "text": "", "need": ""}
		}
		input, _ := json.Marshal(answer)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []map[string]any{
			{"type": "message_start", "message": map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": q.Model,
				"content": []int{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": len(raw) / 4, "output_tokens": 1}}},
			{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprint("toolu_fake", len(raw)), "name": name, "input": map[string]any{}}},
			{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}},
			{"type": "content_block_stop", "index": 0},
			{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": len(input) / 4}},
			{"type": "message_stop"},
		} {
			data, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], data)
		}
	})
}

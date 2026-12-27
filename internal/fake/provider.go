package fake

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Provider stands in for a model provider. It always answers with the calculator plan, so the real
// Claude Code can be run for free. Each request is shown to seen first, if that is set.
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
			tasks = append(tasks, map[string]any{"key": d.Key, "title": d.Title, "proof": d.Proof, "checks": d.Checks, "after": append([]string{}, d.After...)})
		}
		answer := map[string]any{"outcome": "plan", "text": "Two tasks can be done side by side after the first.", "need": "", "tasks": tasks}
		if strings.Contains(string(raw), StuckWord) {
			answer = map[string]any{"outcome": "stuck", "text": "The goal does not say who it is for.", "need": "Who will use this?", "tasks": []int{}}
		}
		input, _ := json.Marshal(answer)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []map[string]any{
			{"type": "message_start", "message": map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": q.Model,
				"content": []int{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": len(raw) / 4, "output_tokens": 1}}},
			{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_fake", "name": "StructuredOutput", "input": map[string]any{}}},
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

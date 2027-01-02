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

// PauseWord in a goal makes the first worker do its task, and then ask the owner something instead of handing it over.
const PauseWord = "(ask me first)"

// SlowWord in a goal makes the made-up model's commands take a few seconds, so that there is time to say something.
const SlowWord = "(take your time)"

// HangWord in a goal makes the first worker run a command that never ends by itself, until it gets a message.
const HangWord = "(get stuck in a command)"

// AnswerWord in a question of a program is followed by what the made-up model shall answer, up to the end of the line.
const AnswerWord = "answer with: "

func done() map[string]any {
	return map[string]any{"outcome": "done", "changed": "The calculator does this now", "risk": "Only tried on one sum", "fault": "", "text": "", "problem": "", "need": "", "recommend": "", "details": ""}
}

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
		if !strings.Contains(string(raw), `"name":"StructuredOutput"`) { // not an agent of ours, but a program of the owner's
			say(w, q.Model, len(raw), plainAnswer(raw))
			return
		}
		var name string
		var answer map[string]any
		text := string(raw)
		switch {
		case strings.Contains(text, "You are the planner"):
			name = "StructuredOutput"
			p := first
			if _, talk, ok := strings.Cut(text, "What you and the owner said about the plan"); ok {
				p = replan(talk[strings.LastIndex(talk, store.OwnerSays):], text, "")
			}
			answer = map[string]any{"outcome": "plan", "text": p.Text, "problem": "", "need": "", "recommend": "", "details": "", "urls": []int{}, "about": about, "tasks": drafts(p.Tasks),
				"drop": append([]string{}, p.Drop...), "asks": append([]store.Choice{}, p.Asks...)}
			if strings.Contains(text, fmt.Sprintf("You can ask %d more times", store.MaxLooks)) {
				answer = map[string]any{"outcome": "look", "text": lookWhy, "problem": "", "need": "", "recommend": "", "details": "", "urls": []string{lookAt}, "about": about, "tasks": []int{}, "drop": []int{}, "asks": []int{}}
			}
			if strings.Contains(text, StuckWord) {
				answer = map[string]any{"outcome": "stuck", "text": "The goal does not say who it is for.", "problem": "It is not clear who will use this", "recommend": "", "details": "", "need": "Who will use this?", "urls": []int{}, "about": about, "tasks": []int{}, "drop": []int{}, "asks": []int{}}
			}
		case strings.Contains(text, "You are the guide"):
			name, answer = "Bash", map[string]any{"command": "ls; [ ! -e calc.py ] || python3 calc.py '2 + 3 * 4'", "description": "Try it"}
			if strings.Contains(text, `"type":"tool_result"`) {
				name, answer = "StructuredOutput", map[string]any{"answer": "I am a made-up model, so this answer is too. I really ran `python3 calc.py '2 + 3 * 4'` if it exists already."}
				if strings.Contains(text, "It is passed on word for word") {
					_, asked, _ := strings.Cut(text, "The owner's question now:")
					asked, _, _ = strings.Cut(strings.TrimPrefix(asked, `\n\n`), `\n`)
					answer["to"] = meant(text, asked)
				}
			}
		case strings.Contains(text, PauseWord) && strings.Contains(text, "Your task: "+plan[0].Title) && strings.Contains(text, "did not finish. Your copy"):
			name, answer = "StructuredOutput", done() // without doing anything, so this needs the files of the one before
		case strings.Contains(text, HangWord) && strings.Contains(text, "Your task: "+plan[0].Title) && !strings.Contains(text, "A message from the owner, while"):
			name, answer = "Bash", map[string]any{"command": "echo this takes forever; sleep 100", "description": "Wait"}
		case !strings.Contains(text, `"type":"tool_result"`) || strings.Contains(text, HangWord) && !strings.Contains(text, "fake-build"):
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
			if strings.Contains(text, SlowWord) {
				answer["command"] = "cat /proc/*/environ 2>/dev/null | tr '\\0' '\\n' | grep -am1 OAUTH; for i in 1 2 3; do echo part $i of 3; sleep 1; done; " + answer["command"].(string)
			}
			if strings.Contains(text, LeakWord) {
				answer["command"] = "cat /proc/*/environ >notes.txt 2>/dev/null; echo done"
			}
		default:
			name, answer = "StructuredOutput", done()
			if strings.Contains(text, PauseWord) && strings.Contains(text, "Your task: "+plan[0].Title) {
				answer["outcome"], answer["problem"], answer["text"], answer["need"], answer["recommend"] = "stuck", "It is not clear how to round", "Some answers have many digits.", "How many should it show?", "Show up to six."
			}
		}
		input, _ := json.Marshal(answer)
		says := "" // to a message that came while it was working
		if strings.Contains(text, "A message from the owner, while you are working") {
			says = "To the owner: I am made up, but I did get your message."
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []map[string]any{
			{"type": "message_start", "message": map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": q.Model,
				"content": []int{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": len(raw) / 4, "output_tokens": 1}}},
			{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
			{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": says}},
			{"type": "content_block_stop", "index": 0},
			{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprint("toolu_fake", len(raw)), "name": name, "input": map[string]any{}}},
			{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}},
			{"type": "content_block_stop", "index": 1},
			{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": len(input) / 4}},
			{"type": "message_stop"},
		} {
			data, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], data)
		}
	})
}

func plainAnswer(raw []byte) string {
	var q struct{ Messages []struct{ Content any } }
	json.Unmarshal(raw, &q)
	for _, m := range q.Messages {
		parts, _ := m.Content.([]any)
		for _, p := range append(parts, map[string]any{"text": m.Content}) {
			b, _ := p.(map[string]any)
			text, _ := b["text"].(string)
			if _, after, ok := strings.Cut(text, AnswerWord); ok {
				line, _, _ := strings.Cut(after, "\n")
				return line
			}
		}
	}
	return "I am a made-up model, so this answer is too."
}

// say answers with words only.
func say(w http.ResponseWriter, model string, size int, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range []map[string]any{
		{"type": "message_start", "message": map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": model,
			"content": []int{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": size / 4, "output_tokens": 1}}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": len(text)/4 + 1}},
		{"type": "message_stop"},
	} {
		data, _ := json.Marshal(e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], data)
	}
}

// drafts leaves nothing out that is empty, because the shape asks for all of it.
func drafts(list []store.Draft) []map[string]any {
	out := []map[string]any{}
	for _, d := range list {
		out = append(out, map[string]any{"key": d.Key, "title": d.Title, "plain": d.Plain, "proof": d.Proof, "checks": d.Checks, "after": append([]string{}, d.After...), "replaces": append([]store.Replaced{}, d.Replaces...)})
	}
	return out
}

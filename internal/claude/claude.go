// Package claude lets the owner's own, unmodified Claude Code take a place in the team.
//
// It runs inside the sandbox: it turns a brief into a prompt, and what Claude Code prints into reports.
package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/krmayankk/perpetual/internal/sandbox"
	"github.com/krmayankk/perpetual/internal/store"
)

// Program is where Claude Code is found inside the sandbox.
const Program = "/claude"

const planner = `You are the planner in a team of agents. You split a goal into tasks. You do not do them.

- Each task is a small piece that one worker can finish and that is useful by itself.
- "proof" says what someone who never saw the work could run or observe to know that it is done. Give exact inputs and outputs where you can.
- "checks" are commands that decide whether the task is done. Nobody judges it in any other way, so together they must cover the proof.
  - Each runs by itself with bash, in the top folder of a fresh copy of the project, and passes if it exits with 0. It has 2 minutes.
  - The machine has bash, git, make, gcc, g++, go, node and python3 with pytest. It has no network, so nothing can be installed or downloaded.
  - The worker sees the checks but cannot change them. Say in the title or proof every file name, command and output format that they rely on.
  - They must fail if the work is missing or wrong. Compare real output with expected output, and include an awkward case. Print what was found, to help the worker.
- "after" lists the keys of tasks that must be finished first. A task may only name tasks listed before it. Leave it empty when work can happen side by side.
- Use as few tasks as the goal needs, and never more than 12.
- Do not add anything the goal does not ask for. Pick the technology yourself, and say why in "text", in one or two plain sentences.

If the goal is unsafe, unlawful, or cannot be planned without an answer from the owner, set "outcome" to "stuck", say what is in the way in "text" and ask your question in "need". Otherwise set it to "plan" and leave "need" empty.
`

const plannerShape = `{"type":"object","additionalProperties":false,"required":["outcome","text","need","tasks"],"properties":{
"outcome":{"type":"string","enum":["plan","stuck"]},"text":{"type":"string"},"need":{"type":"string"},
"tasks":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["key","title","proof","checks","after"],"properties":{
"key":{"type":"string"},"title":{"type":"string"},"proof":{"type":"string"},
"checks":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["name","run"],"properties":{"name":{"type":"string"},"run":{"type":"string"}}}},
"after":{"type":"array","items":{"type":"string"}}}}}}}`

// Run does one brief.
func Run(in io.Reader, out io.Writer, model string) error {
	var b store.Brief
	if err := json.NewDecoder(in).Decode(&b); err != nil {
		return err
	}
	if b.Role != "planner" {
		return fmt.Errorf("Claude Code cannot be a %s yet, because work has no files", b.Role)
	}
	enc := json.NewEncoder(out)
	cmd := exec.Command(Program, "-p", "--output-format", "stream-json", "--verbose", "--model", model,
		"--system-prompt", planner+"\n"+b.Rules, "--json-schema", plannerShape, "--tools", "", "--strict-mcp-config",
		"--setting-sources", "", "--disable-slash-commands", "--no-session-persistence")
	cmd.Env = append(os.Environ(), "ANTHROPIC_BASE_URL="+sandbox.Out,
		"ANTHROPIC_API_KEY=added-outside-the-sandbox", // it wants one, and the door puts in the real one
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_MAX_OUTPUT_TOKENS=16000")
	cmd.Stdin, cmd.Stderr = strings.NewReader(prompt(b)), os.Stderr
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	enc.Encode(store.Report{Type: "progress", Text: "Asking " + model + " for a plan"})
	r, err := Translate(stream, func(text string) { enc.Encode(store.Report{Type: "progress", Text: text}) })
	if exit := cmd.Wait(); err == nil && exit != nil {
		err = fmt.Errorf("Claude Code failed: %w", exit)
	}
	if err != nil {
		return err
	}
	return enc.Encode(r)
}

func prompt(b store.Brief) string {
	p := "The goal, in the owner's words:\n\n" + b.Goal + "\n"
	for _, n := range b.Notes {
		p += "\nA note from the owner: " + n + "\n"
	}
	return p
}

// Translate reads what Claude Code prints, passes on what it says, and returns its result.
func Translate(stream io.Reader, say func(string)) (store.Report, error) {
	lines := bufio.NewReader(stream)
	for {
		line, err := lines.ReadBytes('\n')
		var e struct {
			Type, Subtype, Result string
			IsError               bool `json:"is_error"`
			Message               struct {
				Content json.RawMessage
			}
			Output *struct {
				Outcome, Text, Need string
				Tasks               []store.Draft
			} `json:"structured_output"`
		}
		if json.Unmarshal(line, &e) == nil {
			switch e.Type {
			case "assistant":
				var blocks []struct{ Type, Text string }
				json.Unmarshal(e.Message.Content, &blocks)
				for _, b := range blocks {
					if text := strings.TrimSpace(b.Text); b.Type == "text" && text != "" {
						say(text)
					}
				}
			case "result":
				io.Copy(io.Discard, lines)
				switch o := e.Output; {
				case e.IsError || e.Subtype != "success":
					return store.Report{}, fmt.Errorf("Claude Code gave up (%s): %s", e.Subtype, e.Result)
				case o == nil:
					return store.Report{}, errors.New("Claude Code answered without a plan")
				case o.Outcome == "stuck":
					return store.Report{Type: "stuck", Text: o.Text, Need: o.Need}, nil
				default:
					return store.Report{Type: "plan", Text: o.Text, Tasks: o.Tasks}, nil
				}
			}
		}
		if err != nil {
			return store.Report{}, errors.New("Claude Code stopped without an answer")
		}
	}
}

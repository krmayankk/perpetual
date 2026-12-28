// Package door is an agent's only way out of its sandbox: requests to one model, at one provider.
//
// It runs outside the sandbox. It adds the credential, so the agent never has it, and it refuses
// anything that costs more than is left or that would make the provider fetch things for the agent.
package door

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/krmayankk/perpetual/internal/store"
)

// Door leads to one model.
type Door struct {
	Store    *store.Store      `json:"-"`
	Upstream string            `json:"-"` // the provider, such as https://api.anthropic.com
	Model    string            `json:"model"`
	Limit    int64             `json:"limit"` // millionths of a dollar, for everything ever spent in this home
	Free     bool              `json:"free"`  // the provider is made up, so the dollars are too
	Sign     func(http.Header) `json:"-"`     // adds the credential
	Login    string            `json:"-"`     // or the one login that may pass through, which the agent holds itself
}

// price is dollars per million tokens, which is also millionths of a dollar per token.
type price struct{ input, cacheRead, output float64 }

// Prices are Anthropic's list prices on 2026-12-27. A model that is not here cannot be used.
var Prices = map[string]price{
	"claude-opus-5-6":   {4, 0.20, 20},
	"claude-sonnet-5-6": {2, 0.10, 10},
}

// Keeping input for reuse costs up to twice the price of sending it.
const cacheWrite = 2

const maxRequest = 8 << 20

// Tokens set aside for what the provider adds to a request, mostly a few hundred about using tools.
const providerAdds = 4000

// Open makes a door for one run: a socket to put into its sandbox. close shuts it.
func (d *Door) Open(run, fence int64) (socket string, close func(), err error) {
	dir := filepath.Join(d.Store.Home, "doors")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	socket = filepath.Join(dir, fmt.Sprint(run))
	os.Remove(socket) // left by a crash
	l, err := net.Listen("unix", socket)
	if err != nil {
		return "", nil, fmt.Errorf("could not open a door for the agent: %w", err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.pass(w, r, run, fence)
	})}
	go server.Serve(l)
	return socket, func() { server.Close() }, nil
}

func refuse(w http.ResponseWriter, code int, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Should-Retry", "false")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "invalid_request_error", "message": "perpetual: " + why}})
}

func (d *Door) pass(w http.ResponseWriter, r *http.Request, run, fence int64) {
	if r.Method != "POST" || r.URL.Path != "/v1/messages" {
		refuse(w, http.StatusForbidden, "only model calls may leave the sandbox")
		return
	}
	if d.Login != "" && r.Header.Get("Authorization") != "Bearer "+d.Login {
		refuse(w, http.StatusForbidden, "that is not the login this agent was given")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		refuse(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	most, err := d.check(raw)
	if err != nil {
		refuse(w, http.StatusForbidden, err.Error())
		return
	}
	id, err := d.Store.Reserve(run, fence, most, d.Limit)
	if err != nil {
		refuse(w, http.StatusForbidden, err.Error())
		return
	}
	// Until we know better, assume it cost the most it could.
	used := store.Usage{Model: d.Model, Micros: most, Note: "cut off, so counted at the most it could cost"}
	defer func() { d.Store.Settle(id, used) }()

	req, err := http.NewRequestWithContext(r.Context(), "POST", d.Upstream+"/v1/messages?beta=true", bytes.NewReader(raw))
	if err != nil {
		refuse(w, http.StatusBadGateway, "the provider's address is wrong")
		return
	}
	for _, h := range []string{"Content-Type", "Anthropic-Version", "Anthropic-Beta", "User-Agent"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if d.Login != "" {
		req.Header.Set("Authorization", "Bearer "+d.Login)
	} else {
		d.Sign(req.Header)
	}
	res, err := client.Do(req)
	if err != nil {
		var dial *net.OpError
		if errors.As(err, &dial) && dial.Op == "dial" {
			used = store.Usage{Model: d.Model, Note: "could not reach the provider"}
		}
		refuse(w, http.StatusBadGateway, "could not reach the provider")
		return
	}
	defer res.Body.Close()
	for _, h := range []string{"Content-Type", "Retry-After", "X-Should-Retry", "Request-Id"} {
		if v := res.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	if res.StatusCode != http.StatusOK {
		used = store.Usage{Model: d.Model, Note: fmt.Sprintf("the provider answered %d", res.StatusCode)}
		io.Copy(w, io.LimitReader(res.Body, 1<<20))
		return
	}
	if u, whole := d.relay(w, res.Body); whole {
		used = u
	}
}

// A redirect would take the credential somewhere else, so none is followed.
var client = &http.Client{
	Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 10 * time.Minute, ForceAttemptHTTP2: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Anything not listed is refused, so a new feature of the provider is closed until someone has looked at it.
var allowed = map[string]bool{"model": true, "messages": true, "system": true, "max_tokens": true, "stream": true, "tools": true,
	"tool_choice": true, "thinking": true, "output_config": true, "context_management": true, "metadata": true, "stop_sequences": true}

// check returns the most the request can cost. It reads names exactly and refuses repeated ones,
// so that the provider cannot understand a request differently from us.
func (d *Door) check(raw []byte) (micros int64, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	v, err := read(dec)
	if err != nil {
		return 0, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return 0, errors.New("that is more than one request")
	}
	q, _ := v.(map[string]any)
	for k := range q {
		if !allowed[k] {
			return 0, fmt.Errorf("%q is not allowed in a model call", k)
		}
	}
	p, known := Prices[d.Model]
	most, _ := q["max_tokens"].(float64)
	switch {
	case q["model"] != d.Model || !known:
		return 0, fmt.Errorf("this agent may use %s only, not %v", d.Model, q["model"])
	case q["stream"] != true || most < 1 || most > 1e6:
		return 0, errors.New("a model call must stream and say how long the answer may be")
	}
	for _, t := range list(q["tools"]) {
		tool, _ := t.(map[string]any)
		if kind, set := tool["type"]; tool == nil || set && kind != "custom" { // others run at the provider, which has a network
			return 0, fmt.Errorf("the tool %v runs outside the sandbox", tool["name"])
		}
	}
	for _, m := range list(q["messages"]) {
		message, _ := m.(map[string]any)
		if err := inline(message["content"]); err != nil {
			return 0, err
		}
	}
	// A token is at least one byte, and the provider adds some instructions of its own.
	return int64(float64(len(raw)+providerAdds)*p.input*cacheWrite+most*p.output) + 1, nil
}

func list(v any) []any {
	if v == nil {
		return nil
	}
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{v} // not a list, so whoever looks at it will refuse it
}

// inline makes sure that pictures and documents are in the message, not at an address the provider would fetch.
func inline(content any) error {
	if _, ok := content.(string); ok || content == nil {
		return nil
	}
	for _, c := range list(content) {
		b, _ := c.(map[string]any)
		switch b["type"] {
		case "text", "tool_use", "thinking", "redacted_thinking":
		case "tool_result":
			if err := inline(b["content"]); err != nil {
				return err
			}
		case "image", "document":
			source, _ := b["source"].(map[string]any)
			if source["type"] != "base64" && source["type"] != "text" {
				return errors.New("the provider would have to fetch something for this")
			}
		default:
			return fmt.Errorf("%v is not allowed in a message", b["type"])
		}
	}
	return nil
}

// read decodes one value, refusing a name that appears twice in the same object.
func read(dec *json.Decoder) (any, error) {
	bad := errors.New("that is not a model call")
	t, err := dec.Token()
	if err != nil {
		return nil, bad
	}
	switch t {
	case json.Delim('{'):
		out := map[string]any{}
		for dec.More() {
			k, err := dec.Token()
			name, ok := k.(string)
			if err != nil || !ok {
				return nil, bad
			}
			if _, twice := out[name]; twice {
				return nil, fmt.Errorf("%q appears twice", name)
			}
			if out[name], err = read(dec); err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, err := read(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err = dec.Token()
		return out, err
	}
	return t, nil
}

// relay passes the answer on as it arrives, and adds up what it used. whole is false if it was cut off.
func (d *Door) relay(w http.ResponseWriter, body io.Reader) (u store.Usage, whole bool) {
	u.Model = d.Model
	flush := http.NewResponseController(w)
	lines := bufio.NewReader(body)
	for {
		line, err := lines.ReadString('\n')
		io.WriteString(w, line) // carry on if the agent is gone: the end says what it cost
		if line == "\n" {
			flush.Flush()
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			var e struct {
				Type    string
				Message struct{ Usage usage }
				Usage   usage
			}
			json.Unmarshal([]byte(data), &e)
			for _, n := range []usage{e.Message.Usage, e.Usage} { // totals so far, so the largest counts
				u.Input, u.CacheWrite = max(u.Input, n.Input), max(u.CacheWrite, n.CacheWrite)
				u.CacheRead, u.Output = max(u.CacheRead, n.CacheRead), max(u.Output, n.Output)
			}
			whole = whole || e.Type == "message_stop"
		}
		if err != nil {
			p := Prices[d.Model]
			u.Micros = int64(float64(u.Input)*p.input+float64(u.CacheWrite)*p.input*cacheWrite+
				float64(u.CacheRead)*p.cacheRead+float64(u.Output)*p.output) + 1
			return u, whole
		}
	}
}

type usage struct {
	Input      int64 `json:"input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	Output     int64 `json:"output_tokens"`
}

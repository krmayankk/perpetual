package door

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/krmayankk/perpetual/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const answer = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_creation_input_tokens":100,"cache_read_input_tokens":500,"output_tokens":1}}}

event: message_delta
data: {"type":"message_delta","usage":{"output_tokens":200}}

event: message_stop
data: {"type":"message_stop"}

`

// 1000*$2 + 100*$2*2 + 500*$0.10 + 200*$10, per million, rounded up
const answerCost = 2000 + 400 + 50 + 2000 + 1

type setup struct {
	*Door
	run    *store.Grant
	calls  atomic.Int64
	client *http.Client
	last   atomic.Pointer[http.Header]
}

// open gives one run a door to a provider that behaves as told.
func open(t *testing.T, limit int64, provider http.HandlerFunc) *setup {
	t.Helper()
	s, err := store.Open(t.TempDir())
	must(t, err)
	t.Cleanup(func() { s.Close() })
	must(t, s.SetBudget(store.Request{Source: "t", ID: "b"}, limit))
	must(t, s.AddGoal(store.Request{Source: "t", ID: "1"}, "g"))
	g, err := s.Next("planner", "planner", time.Minute)
	must(t, err)
	x := &setup{run: g}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x.calls.Add(1)
		x.last.Store(&r.Header)
		provider(w, r)
	}))
	t.Cleanup(up.Close)
	x.Door = &Door{Store: s, Upstream: up.URL, Model: "claude-sonnet-5-6",
		Sign: func(h http.Header) { h.Set("X-Api-Key", "real-key") }}
	socket, shut, err := x.Open(g.Run, g.Fence)
	must(t, err)
	t.Cleanup(shut)
	x.client = &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return net.Dial("unix", socket)
	}}}
	return x
}

func (x *setup) send(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://door"+path, strings.NewReader(body))
	must(t, err)
	req.Header.Set("X-Api-Key", "placeholder")
	req.Header.Set("Authorization", "Bearer smuggled")
	res, err := x.client.Do(req)
	must(t, err)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func (x *setup) paid(t *testing.T) (calls []string) {
	t.Helper()
	events, err := x.Store.Events(0, 1e6)
	must(t, err)
	for _, e := range events {
		if e.Type == "model.called" {
			calls = append(calls, string(e.Body))
		}
	}
	return calls
}

func ok(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) }

const good = `{"model":"claude-sonnet-5-6","max_tokens":1000,"stream":true,"messages":[{"role":"user","content":"hi"}]}`

func TestAModelCallPassesWithTheRealKeyAndIsPaidFor(t *testing.T) {
	x := open(t, 1e6, ok)
	code, body := x.send(t, "POST", "/v1/messages?beta=true", good)
	if code != 200 || body != answer {
		t.Fatalf("%d %s", code, body)
	}
	if x.last.Load().Get("X-Api-Key") != "real-key" || x.last.Load().Get("Authorization") != "" {
		t.Fatalf("the provider saw %v", *x.last.Load())
	}
	calls := x.paid(t)
	if len(calls) != 1 || !strings.Contains(calls[0], fmt.Sprintf(`"micros":%d`, answerCost)) {
		t.Fatalf("recorded %s", calls)
	}
}

func TestI11NothingElseGetsOut(t *testing.T) {
	x := open(t, 100e6, ok)
	with := func(extra string) string { return strings.Replace(good, `"stream"`, extra+`,"stream"`, 1) }
	message := func(content string) string { return strings.Replace(good, `"hi"`, content, 1) }
	for name, c := range map[string][3]string{
		"another method":        {"GET", "/v1/messages", ""},
		"files":                 {"POST", "/v1/files", good},
		"a longer path":         {"POST", "/v1/messages/batches", good},
		"a path that climbs":    {"POST", "/v1/messages/../files", good},
		"another model":         {"POST", "/v1/messages", strings.Replace(good, "sonnet", "fable", 1)},
		"no stream":             {"POST", "/v1/messages", strings.Replace(good, "true", "false", 1)},
		"no length":             {"POST", "/v1/messages", strings.Replace(good, "1000", "0", 1)},
		"a negative length":     {"POST", "/v1/messages", strings.Replace(good, "1000", "-1000000", 1)},
		"not JSON":              {"POST", "/v1/messages", "hello"},
		"two requests":          {"POST", "/v1/messages", good + good},
		"the provider's search": {"POST", "/v1/messages", with(`"tools":[{"type":"web_fetch_20260318","name":"web_fetch"}]`)},
		"a tool, twice typed":   {"POST", "/v1/messages", with(`"tools":[{"type":"web_fetch_20260318","type":"custom","name":"f"}]`)},
		"a tool, oddly typed":   {"POST", "/v1/messages", with(`"tools":[{"type":"web_fetch_20260318","Type":"custom","name":"f"}]`)},
		"a tool, untyped":       {"POST", "/v1/messages", with(`"tools":[{"type":null,"name":"f"}]`)},
		"tools, not a list":     {"POST", "/v1/messages", with(`"tools":{"type":"web_fetch_20260318"}`)},
		"other servers":         {"POST", "/v1/messages", with(`"mcp_servers":[{"type":"url","url":"https://example.com"}]`)},
		"a faster, dearer way":  {"POST", "/v1/messages", with(`"speed":"fast"`)},
		"a second model":        {"POST", "/v1/messages", with(`"model":"claude-opus-5-6"`)},
		"a picture by address":  {"POST", "/v1/messages", message(`[{"type":"image","source":{"type":"url","url":"https://example.com/?secret"}}]`)},
		"the same, in a result": {"POST", "/v1/messages", message(`[{"type":"tool_result","content":[{"type":"document","source":{"type":"url","url":"https://example.com"}}]}]`)},
		"an unknown block":      {"POST", "/v1/messages", message(`[{"type":"something_new"}]`)},
	} {
		if code, body := x.send(t, c[0], c[1], c[2]); code != 403 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if n := x.calls.Load(); n != 0 {
		t.Errorf("%d requests reached the provider", n)
	}
	if calls := x.paid(t); len(calls) != 0 {
		t.Errorf("refused requests were paid for: %v", calls)
	}
}

func TestSpendingNeverPassesTheLimit(t *testing.T) {
	const limit = 200_000 // $0.20
	x := open(t, limit, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10 * time.Millisecond)
		// The dearest answer the request allows.
		io.WriteString(w, strings.Replace(answer, `"output_tokens":200`, `"output_tokens":1000`, 1))
	})
	var refused atomic.Int64
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			code, body := x.send(t, "POST", "/v1/messages", good)
			if code == 403 && strings.Contains(body, "spending limit") {
				refused.Add(1)
			} else if code != 200 {
				t.Errorf("%d %s", code, body)
			}
		})
	}
	wg.Wait()
	const each = 2000 + 400 + 50 + 10000 + 1
	paid := x.calls.Load() * each
	if paid > limit || refused.Load() == 0 || x.calls.Load() == 0 {
		t.Fatalf("paid %d of %d in %d calls, %d refused", paid, limit, x.calls.Load(), refused.Load())
	}
}

func TestWhatAnAnswerCostsWhenItGoesWrong(t *testing.T) {
	most := (len(good)+providerAdds)*2*2 + 1000*10 + 1 // the request, at the dearest price, and the longest answer
	for name, c := range map[string]struct {
		provider http.HandlerFunc
		code     int
		free     bool
	}{
		"refused by the provider": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(529) }, 529, true},
		"sent elsewhere":          {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", 307) }, 307, true},
		"cut off half way": {func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, answer[:strings.Index(answer, "event: message_stop")])
		}, 200, false},
	} {
		x := open(t, 1e6, c.provider)
		if code, _ := x.send(t, "POST", "/v1/messages", good); code != c.code {
			t.Errorf("%s: %d", name, code)
		}
		if n := x.calls.Load(); n != 1 {
			t.Errorf("%s: %d calls", name, n)
		}
		calls := x.paid(t)
		want := most
		if c.free {
			want = 0
		}
		if len(calls) != 1 || !strings.Contains(calls[0], fmt.Sprintf(`"micros":%d,`, want)) {
			t.Errorf("%s: %s", name, calls)
		}
	}
}

func TestAStoppedRunCannotSpend(t *testing.T) {
	x := open(t, 1e6, ok)
	must(t, x.Store.Kill(store.Request{Source: "t", ID: "k"}, 0))
	if code, body := x.send(t, "POST", "/v1/messages", good); code != 403 || x.calls.Load() != 0 {
		t.Fatalf("%d %s", code, body)
	}
}

// A crash between sending a request and hearing its cost must not make it free.
func TestAnUnsettledCallKeepsItsPlace(t *testing.T) {
	x := open(t, 1e6, ok)
	if _, err := x.Store.Reserve(x.run.Run, x.run.Fence, 995_000); err != nil {
		t.Fatal(err)
	}
	if code, _ := x.send(t, "POST", "/v1/messages", good); code != 403 {
		t.Fatalf("%d: the set-aside money was forgotten", code)
	}
}

// I11: with a subscription the agent holds its login, and the door lets that one through and no other.
func TestOnlyItsOwnLoginPasses(t *testing.T) {
	x := open(t, 1e6, ok)
	x.Door.Login = "mine"
	if code, body := x.send(t, "POST", "/v1/messages", good); code != 403 || x.calls.Load() != 0 || len(x.paid(t)) != 0 {
		t.Errorf("someone else's login: %d %s", code, body)
	}
	x.Door.Login = "smuggled"
	if code, _ := x.send(t, "POST", "/v1/messages", good); code != 200 {
		t.Errorf("its own login: %d", code)
	}
	if h := x.last.Load(); h.Get("Authorization") != "Bearer smuggled" || h.Get("X-Api-Key") != "" {
		t.Errorf("sent %v", h)
	}
}

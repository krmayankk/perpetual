"""The Claude adapter against a local stand-in for the API: no key, no cost."""
import json
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest import mock

from perpetual import agent
from perpetual.model import MAX_OUTPUT, Claude, NotSent

BLOCKS = [
    ({"type": "thinking", "thinking": "", "signature": ""},
     [{"type": "thinking_delta", "thinking": "hm"}, {"type": "signature_delta", "signature": "sig"}]),
    ({"type": "text", "text": ""}, [{"type": "text_delta", "text": "Hello "}, {"type": "text_delta", "text": "there"}]),
    ({"type": "tool_use", "id": "toolu_1", "name": "run", "input": {}},
     [{"type": "input_json_delta", "partial_json": '{"command": '}, {"type": "input_json_delta", "partial_json": '"ls"}'}]),
]
USAGE = {"input_tokens": 10, "cache_creation_input_tokens": 1000, "cache_read_input_tokens": 5000, "output_tokens": 1}


class FakeAPI(BaseHTTPRequestHandler):
    mode, requests = "ok", []

    def log_message(self, *a):
        pass

    def emit(self, type, **data):
        self.wfile.write(f"event: {type}\ndata: {json.dumps({'type': type, **data})}\n\n".encode())
        self.wfile.flush()

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.requests.append(body)
        if self.mode == "refuse":
            answer = json.dumps({"type": "error", "error": {"type": "authentication_error", "message": "bad key"}}).encode()
            self.send_response(401)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(answer)))
            self.end_headers()
            return self.wfile.write(answer)
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        try:
            self.emit("message_start", message={"id": "m", "type": "message", "role": "assistant", "model": body["model"],
                                                "content": [], "stop_reason": None, "stop_sequence": None, "usage": USAGE})
            if self.mode == "error":
                return self.emit("error", error={"type": "overloaded_error", "message": "Overloaded"})
            if self.mode == "hang":
                time.sleep(20)
            for i, (start, deltas) in enumerate(BLOCKS):
                self.emit("content_block_start", index=i, content_block=start)
                for d in deltas:
                    self.emit("content_block_delta", index=i, delta=d)
                self.emit("content_block_stop", index=i)
            self.emit("message_delta", delta={"stop_reason": "tool_use", "stop_sequence": None}, usage={"output_tokens": 200})
            self.emit("message_stop")
        except OSError:
            pass


class ClaudeTest(unittest.TestCase):
    def setUp(self):
        FakeAPI.requests = []
        server = ThreadingHTTPServer(("127.0.0.1", 0), FakeAPI)
        server.daemon_threads = True
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        with mock.patch.dict("os.environ", ANTHROPIC_API_KEY="test", ANTHROPIC_BASE_URL=f"http://127.0.0.1:{server.server_port}"):
            self.claude = Claude()
        self.text = []

    def call(self, mode):
        FakeAPI.mode = mode
        return self.claude.call(agent.SYSTEM, agent.TOOLS, [{"role": "user", "content": "hi"}], self.text.append)

    def test_reply_text_tools_and_cost(self):
        r = self.call("ok")
        self.assertEqual("".join(self.text), "Hello there")
        self.assertEqual((r.stop, [b["type"] for b in r.content]), ("tool_use", ["thinking", "text", "tool_use"]))
        self.assertEqual(r.content[0]["signature"], "sig")
        self.assertIsNone(agent.invalid("run", r.content[2]["input"]))
        self.assertAlmostEqual(r.cost, (10 * 4 + 1000 * 5 + 5000 * 0.2 + 200 * 20) / 1e6)
        self.assertLess(r.cost, self.claude.worst_case(6010))
        self.assertEqual(FakeAPI.requests[0]["max_tokens"], MAX_OUTPUT)

    def test_replies_can_be_sent_back(self):
        content = json.loads(json.dumps(self.call("ok").content))    # as stored and reloaded
        self.assertEqual(set(content[2]), {"type", "id", "name", "input"}, "only fields the API accepts back")
        self.assertEqual(set(content[1]), {"type", "text"})

    def test_refused_request_costs_nothing_and_is_not_retried(self):
        with self.assertRaises(NotSent) as c:
            self.call("refuse")
        self.assertFalse(c.exception.retry)

    def test_failure_after_the_answer_began_is_not_called_free(self):
        with self.assertRaises(ConnectionError):
            self.call("error")

    def test_cancel_closes_a_silent_stream(self):
        errors = []

        def target():
            try:
                self.call("hang")
            except Exception as e:
                errors.append(e)
        t = threading.Thread(target=target, daemon=True)
        t.start()
        while not self.claude._stream:
            time.sleep(0.01)
        time.sleep(0.5)    # let the reader block on the silent connection
        self.claude.cancel()
        t.join(5)
        self.assertFalse(t.is_alive())
        self.assertIsInstance(errors[0], ConnectionError)


if __name__ == "__main__":
    unittest.main()

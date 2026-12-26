"""The live view: one page, a stream of events, and four buttons' worth of POSTs.

It listens on this machine only. Other web pages open in the same browser could still try to
send it requests, so it checks the Host header and requires a header browsers will not send
across sites without permission.
"""
from __future__ import annotations

import json
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from .engine import Engine
from .store import Stopped

PAGE = Path(__file__).with_name("ui.html")


def make_server(engine: Engine, port: int) -> ThreadingHTTPServer:
    store = engine.store

    def state() -> dict:
        return {"engaged": store.engaged(), "spent": store.spent_today(), "cap": engine.cap,
                "model": engine.model.name, "note": engine.model.note, "typing": engine.typing}

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def _send(self, code: int, body: bytes, kind="application/json"):
            self.send_response(code)
            self.send_header("Content-Type", kind)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Content-Security-Policy",
                             "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "
                             "connect-src 'self'; frame-ancestors 'none'")
            self.end_headers()
            self.wfile.write(body)

        def _reply(self, code: int, **body):
            self._send(code, json.dumps(body).encode())

        def _local(self) -> bool:
            port = self.server.server_address[1]
            return self.headers.get("Host") in (f"127.0.0.1:{port}", f"localhost:{port}")

        def do_GET(self):
            if not self._local():
                return self._reply(403, error="local use only")
            if self.path == "/":
                return self._send(200, PAGE.read_bytes(), "text/html; charset=utf-8")
            if self.path == "/stream":
                return self._stream()
            self._reply(404, error="not found")

        def _stream(self):
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            last, shown = int(self.headers.get("Last-Event-ID") or 0), None
            quiet = time.time()
            try:
                while True:
                    out = ""
                    for e in store.events(after=last, limit=500):
                        last = e["id"]
                        out += f"id: {last}\ndata: {json.dumps(e)}\n\n"
                    if (now := state()) != shown:
                        shown = now
                        out += f"event: state\ndata: {json.dumps(now)}\n\n"
                    if not out and time.time() - quiet > 15:
                        out = ": still here\n\n"
                    if out:
                        self.wfile.write(out.encode())
                        self.wfile.flush()
                        quiet = time.time()
                    time.sleep(0.15)
            except OSError:
                pass    # the page was closed; the work carries on

        def do_POST(self):
            if not self._local() or self.headers.get("X-Perpetual") != "1":
                return self._reply(403, error="local use only")
            try:
                body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
                run, text = body.get("run"), (body.get("text") or "").strip()
                check = (body.get("check") or "").strip() or None
                if run is not None and not isinstance(run, int):
                    raise ValueError("run must be a number")
            except (ValueError, AttributeError) as e:
                return self._reply(400, error=str(e))
            if self.path == "/kill":
                engine.kill(run)
            elif self.path == "/release":
                store.release()
            elif self.path == "/goal" and text:
                try:
                    return self._reply(200, run=store.submit(text, check))
                except Stopped:
                    return self._reply(409, error="The kill switch is on. Release it first.")
            elif self.path == "/message" and text and run is not None:
                if store.status(run) != "open":
                    return self._reply(409, error="That run has ended.")
                store.record(run, "you", "builder", "message", text=text)
            else:
                return self._reply(400, error="nothing to do")
            self._reply(200)

    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    server.daemon_threads = True
    return server

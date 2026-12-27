"""The chief of staff. Plain code: it wakes the agent, runs its tools and enforces the rules."""
from __future__ import annotations

import fcntl
import threading
import time
from pathlib import Path

from . import agent
from .model import NotSent
from .sandbox import Sandbox, remove_all
from .store import OverBudget, Stopped, Store

MAX_FAILURES = 3    # model errors, or turns without a tool call, in a row


class Engine:
    def __init__(self, home: Path, model, cap: float, poll: float = 0.1):
        self.home, self.model, self.cap, self.poll = home, model, cap, poll
        home.mkdir(parents=True, exist_ok=True)
        self._lockfile = open(home / "lock", "w")
        try:
            fcntl.flock(self._lockfile, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SystemExit(f"Another engine is already using {home}")
        self.store = Store(home / "events.db")
        self.typing = ""    # what the agent is saying right now; shown live, recorded when complete
        self._recover()

    def _recover(self) -> None:
        """After a crash, end the run that was in progress. (Step 2 will resume it instead.)"""
        remove_all(self.home)
        for run in self.store.open_runs():
            if any(e["type"] == "run.started" for e in self.store.events(run=run)):
                self.store.record(run, "engine", "you", "run.interrupted")

    def serve(self) -> None:
        while True:
            for run in self.store.open_runs():
                self.work(run)
            time.sleep(self.poll)

    def kill(self, run: int | None = None) -> None:
        """Record first, so the gate is shut before anything is torn down."""
        self.store.kill(run)
        remove_all(self.home, run)

    # --- one run -------------------------------------------------------------------

    def work(self, run: int) -> None:
        sandbox = None
        try:
            self.store.gate(run, "engine", "builder", "run.started", model=self.model.name)
            sandbox = Sandbox(self.home, run)
            self._loop(run, sandbox)
        except Stopped:
            pass    # the kill or ending is already on record
        except Exception as e:
            self.store.record(run, "engine", "you", "run.failed", reason=f"{type(e).__name__}: {e}")
        finally:
            self.typing = ""
            if sandbox:
                sandbox.remove()

    def _loop(self, run: int, sandbox: Sandbox) -> None:
        goal = self.store.events(run=run)[0]["body"]
        failures = 0
        while True:
            reply = self._think(run)
            if reply is None:
                failures += 1
                if failures == MAX_FAILURES:
                    raise RuntimeError(f"the model call failed {failures} times in a row")
                self._wait(run, 2 ** failures)
                continue
            if reply.stop == "refusal":
                raise RuntimeError("the model declined to continue")
            calls = [b for b in reply.content if b["type"] == "tool_use"]
            for call in calls:
                if reply.stop != "tool_use":    # cut off part way, so the input cannot be trusted
                    self._result(run, call, False, "Not run: your reply was cut off. Use smaller steps.")
                elif self._act(run, sandbox, call, goal["check"]):
                    return
            failures = 0 if calls else failures + 1
            if failures == MAX_FAILURES:
                raise RuntimeError("the agent stopped working without finishing")
            if not calls:
                self.store.record(run, "engine", "builder", "nudge",
                                  text="You replied without using a tool. If work remains, take the next safe step "
                                       "towards the goal. If the goal is met, call `finish`. If you cannot meet it "
                                       "safely and honestly, call `stuck`.")

    def _think(self, run: int):
        """One model call. Returns None if it failed and may be retried."""
        events = self.store.events(run=run)
        messages = agent.conversation(events)
        reserve = self.model.worst_case(agent.input_bound(events, messages))
        request = self._reserve(run, reserve)
        self.typing = ""

        def on_text(text):
            self.typing += text

        try:
            reply = self._interruptible(
                run, lambda: self.model.call(agent.SYSTEM, agent.TOOLS, messages, on_text), self.model.cancel)
        except NotSent as e:
            self.store.record(run, "engine", "you", "model.error", request=request, reason=str(e), cost=0)
            if not e.retry:
                raise
            return None
        except (OSError, ValueError) as e:    # dropped connection or unreadable reply
            self.store.record(run, "engine", "you", "model.error", request=request, reason=str(e))
            return None
        finally:
            self.typing = ""
        self.store.record(run, "builder", "engine", "model.reply", request=request, content=reply.content,
                          stop=reply.stop, usage=reply.usage, cost=reply.cost)
        return reply

    def _reserve(self, run: int, reserve: float) -> int:
        """Pass the gate, waiting for tomorrow's budget if today's is used up."""
        waiting = False
        while True:
            try:
                return self.store.gate(run, "engine", "builder", "model.request", reserve, self.cap)
            except OverBudget:
                if not waiting:
                    waiting = True
                    self.store.record(run, "engine", "you", "budget.wait", needed=reserve, cap=self.cap)
                self._wait(run, 5)

    def _act(self, run: int, sandbox: Sandbox, call: dict, given_check: str | None) -> bool:
        """Run one tool call. True if it finished the run."""
        name, args = call["name"], call["input"]
        if problem := agent.invalid(name, args):
            self._result(run, call, False, problem)
            return False
        if name == "stuck":
            self.store.record(run, "engine", "you", "run.failed",
                              reason=f"The builder stopped and needs you. {args['reason']} {args['need']}")
            return True
        if name == "finish" and given_check:
            args = {**args, "check": given_check}    # the owner's check always wins
        action = {
            "run": lambda: sandbox.run(args["command"]),
            "write_file": lambda: sandbox.write(args["path"], args["content"]),
            "edit_file": lambda: sandbox.edit(args["path"], args["old"], args["new"]),
            "finish": lambda: sandbox.run(args["check"], seconds=600),
        }[name]
        self.store.gate(run, "builder", "sandbox", "tool.start", call=call["id"], tool=name, input=args)
        code, output = self._interruptible(run, action, lambda: None)    # kill removes the container
        self._result(run, call, code == 0, output if code == 0 else f"{output}\n[exit code {code}]")
        if name == "finish" and code == 0:
            self.store.gate(run, "engine", "you", "run.done", summary=args["summary"], check=args["check"],
                            checked_by="you" if given_check else "builder")
            return True
        return False

    def _result(self, run, call, ok, output) -> None:
        self.store.record(run, "sandbox", "builder", "tool.result", call=call["id"], ok=ok, output=output)

    def _interruptible(self, run: int, action, cancel):
        """Do something slow, but let go within a moment of a kill, even if it hangs."""
        box = {}

        def target():
            try:
                box["value"] = action()
            except BaseException as e:
                box["error"] = e

        thread = threading.Thread(target=target, daemon=True)
        thread.start()
        while thread.is_alive():
            thread.join(self.poll)
            self._stop_if_killed(run, cancel)
        self._stop_if_killed(run, cancel)
        if "error" in box:
            raise box["error"]
        return box["value"]

    def _stop_if_killed(self, run: int, cancel=lambda: None) -> None:
        if self.store.status(run) != "open":
            cancel()
            raise Stopped

    def _wait(self, run: int, seconds: float) -> None:
        end = time.time() + seconds
        while time.time() < end:
            self._stop_if_killed(run)
            time.sleep(self.poll)

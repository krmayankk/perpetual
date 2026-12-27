"""The models an agent can think with: Claude, or a fixed script that costs nothing.

Both take the conversation so far and return a `Reply`.
"""
from __future__ import annotations

import socket
import time
from dataclasses import dataclass
from typing import Callable

MAX_OUTPUT = 32_000   # bounds the worst case of one call; the budget reserves for it


@dataclass
class Reply:
    content: list[dict]
    stop: str
    usage: dict
    cost: float


class NotSent(Exception):
    """The API turned the request away, so it cost nothing."""

    def __init__(self, message: str, retry: bool):
        super().__init__(message)
        self.retry = retry


class Claude:
    name = "claude-opus-5-6"
    note = ""
    # Dollars per million tokens, checked 2026-12-26.
    PRICE = {"input_tokens": 4.00, "cache_creation_input_tokens": 5.00,
             "cache_read_input_tokens": 0.20, "output_tokens": 20.00}

    def __init__(self):
        import anthropic
        self._sdk = anthropic
        self._client = anthropic.Anthropic()
        self._stream = None

    def worst_case(self, input_tokens: int) -> float:
        p = self.PRICE
        return (input_tokens * p["cache_creation_input_tokens"] + MAX_OUTPUT * p["output_tokens"]) / 1e6

    def call(self, system: str, tools: list, messages: list, on_text: Callable[[str], None]) -> Reply:
        import httpx2    # the SDK's own HTTP library
        sdk = self._sdk
        opened = False
        try:
            with self._client.messages.stream(
                model=self.name, max_tokens=MAX_OUTPUT, system=system, messages=messages,
                tools=[{**t, "eager_input_streaming": True} for t in tools],
                thinking={"type": "adaptive", "display": "summarized"},
                output_config={"effort": "medium"},
                cache_control={"type": "ephemeral"},
            ) as stream:
                opened, self._stream = True, stream
                for event in stream:
                    if event.type == "text":
                        on_text(event.text)
                message = stream.get_final_message()
                if message.stop_reason is None:    # the connection ended early; this is not a reply
                    raise ConnectionError("the reply was cut off")
        except sdk.APIStatusError as e:
            if opened:    # it began answering, so it may be billed
                raise ConnectionError(e.message) from e
            raise NotSent(e.message, retry=e.status_code == 429 or e.status_code >= 500) from e
        except (sdk.APIConnectionError, httpx2.HTTPError) as e:
            raise ConnectionError(str(e) or type(e).__name__) from e
        finally:
            self._stream = None
        usage = {k: getattr(message.usage, k) or 0 for k in self.PRICE}
        return Reply(content=[b.to_dict() for b in message.content], stop=message.stop_reason,
                     usage=usage, cost=sum(usage[k] * p for k, p in self.PRICE.items()) / 1e6)

    def cancel(self) -> None:
        if stream := self._stream:
            # Closing does not wake a thread already waiting for data. Shutting the socket down does.
            sock = stream.response.extensions["network_stream"].get_extra_info("socket")
            try:
                sock.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass    # already closed


class Scripted:
    """Plays a fixed script through the real engine, gate and sandbox. For demos and tests."""
    name = "scripted demo"
    note = "Scripted demo: it always builds the same calculator, whatever you ask."

    def __init__(self, script: list[list[dict]] | None = None, pause: float = 1.5):
        self.script = CALCULATOR if script is None else script
        self.pause = pause
        self._cancelled = False

    def worst_case(self, input_tokens: int) -> float:
        return 0.0

    def call(self, system, tools, messages, on_text) -> Reply:
        self._cancelled = False
        turn = sum(m["role"] == "assistant" for m in messages)
        blocks = self.script[min(turn, len(self.script) - 1)]
        for block in blocks:
            for word in block.get("text", "").split(" "):
                if self._cancelled:
                    raise ConnectionError("cancelled")
                on_text(word + " ")
                time.sleep(self.pause / 25)
        time.sleep(self.pause)
        content = [{**b, "id": f"toolu_{turn}_{i}"} if b["type"] == "tool_use" else b
                   for i, b in enumerate(blocks)]
        uses_tool = any(b["type"] == "tool_use" for b in blocks)
        return Reply(content, "tool_use" if uses_tool else "end_turn", {}, 0.0)

    def cancel(self) -> None:
        self._cancelled = True


def say(text: str) -> dict:
    return {"type": "text", "text": text}


def use(name: str, **args) -> dict:
    return {"type": "tool_use", "name": name, "input": args}


CALCULATOR = [
    [say("I'll use Python: it is already here and a calculator needs nothing more. First a small "
         "parser, so that multiplication binds tighter than addition."),
     use("write_file", path="calc.py", content='''import re
import sys


def evaluate(text):
    tokens = re.findall(r"\\d+\\.?\\d*|[-+*/()]", text)

    def factor():
        t = tokens.pop(0)
        if t == "(":
            value = total()
            tokens.pop(0)
            return value
        return float(t)

    def product():
        value = factor()
        while tokens and tokens[0] in "*/":
            value = value * factor() if tokens.pop(0) == "*" else value / factor()
        return value

    def total():
        value = product()
        while tokens and tokens[0] in "+-":
            value = value + product() if tokens.pop(0) == "+" else value - product()
        return value

    return total()


if __name__ == "__main__":
    print(f"{evaluate(' '.join(sys.argv[1:])):g}")
''')],
    [say("Now tests, including the awkward case of a negative number."),
     use("write_file", path="test_calc.py", content='''import pytest
from calc import evaluate


@pytest.mark.parametrize("text, expected", [
    ("1 + 2", 3), ("2 + 3 * 4", 14), ("(2 + 3) * 4", 20),
    ("10 - 4 - 3", 3), ("8 / 4 / 2", 1), ("-5 + 2", -3), ("2 * -3", -6),
])
def test_evaluate(text, expected):
    assert evaluate(text) == expected
'''),
     use("run", command="python3 -m pytest -q -p no:cacheprovider")],
    [say("Both negative cases fail: the parser expects a number and meets a minus sign. A factor "
         "should be allowed to start with one."),
     use("edit_file", path="calc.py", old="        return float(t)",
         new='        if t == "-":\n            return -factor()\n        return float(t)'),
     use("run", command="python3 -m pytest -q -p no:cacheprovider && python3 calc.py '2 * (3 + 4) - -1'")],
    [say("All seven pass, and it works from the command line."),
     use("finish", summary="A command-line calculator with brackets, precedence and negative numbers.",
         check="python3 -m pytest -q -p no:cacheprovider")],
]

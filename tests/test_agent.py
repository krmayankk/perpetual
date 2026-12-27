import json
import unittest

from perpetual import agent


def event(id, type, **body):
    return {"id": id, "type": type, "body": body}


CALL = {"type": "tool_use", "id": "t1", "name": "run", "input": {"command": "ls"}}
EVENTS = [
    event(1, "goal", text="g", check=None),
    event(2, "model.request"),
    event(3, "message", text="use Go"),    # arrives while the model is thinking
    event(4, "model.reply", request=2, content=[CALL], usage={"input_tokens": 100, "output_tokens": 50}),
    event(5, "tool.result", call="t1", ok=False, output=""),
    event(6, "model.request"),
]


class AgentTest(unittest.TestCase):
    def test_mid_call_message_waits_and_follows_tool_results(self):
        first, reply, second = agent.conversation(EVENTS)
        self.assertEqual(len(first["content"]), 1)
        self.assertEqual(reply["content"], [CALL])
        self.assertEqual([b["type"] for b in second["content"]], ["tool_result", "text"])
        self.assertTrue(second["content"][0]["is_error"])

    def test_history_only_grows(self):
        seen = []
        for n in range(1, len(EVENTS) + 1):
            if EVENTS[n - 1]["type"] == "model.request":
                now = agent.conversation(EVENTS[:n])
                self.assertEqual(now[:len(seen)], seen)
                seen = now

    def test_input_bound_uses_known_usage_then_counts_bytes(self):
        newer = len(json.dumps([EVENTS[2]["body"], EVENTS[4]["body"]]).encode())
        self.assertEqual(agent.input_bound(EVENTS, []), 2_000 + 150 + newer)

    def test_bad_tool_input_is_refused(self):
        self.assertIsNone(agent.invalid("run", {"command": "ls"}))
        for name, args in [("nope", {}), ("run", {}), ("run", {"command": 1}), ("run", "ls"),
                           ("run", {"command": "ls", "extra": "x"})]:
            self.assertIsNotNone(agent.invalid(name, args), (name, args))


if __name__ == "__main__":
    unittest.main()

"""The whole loop with a scripted model and real containers. Needs Docker."""
import http.client
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

from perpetual import sandbox
from perpetual.engine import Engine
from perpetual.model import Reply, Scripted, say, use
from perpetual.server import make_server


def containers(home):
    return subprocess.run(["docker", "ps", "-aq", "--filter", f"label={sandbox.label(home)}"],
                          capture_output=True, text=True, check=True).stdout.split()


class Priced(Scripted):
    def __init__(self, script, reserve, cost):
        super().__init__(script, pause=0)
        self.reserve, self.price, self.calls = reserve, cost, 0

    def worst_case(self, input_tokens):
        return self.reserve

    def call(self, *a):
        self.calls += 1
        r = super().call(*a)
        return Reply(r.content, r.stop, r.usage, self.price)


class EngineTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        sandbox.build_image()

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.home = Path(self.dir.name)
        self.addCleanup(self.dir.cleanup)
        self.addCleanup(sandbox.remove_all, self.home)

    def engine(self, script=None, model=None, cap=5.0):
        e = Engine(self.home, model or Scripted(script, pause=0), cap, poll=0.02)
        self.addCleanup(e._lockfile.close)
        return e

    def start(self, engine, goal="x", check=None):
        run = engine.store.submit(goal, check)
        t = threading.Thread(target=engine.work, args=(run,), daemon=True)
        t.start()
        return run, t

    def until(self, engine, type, seconds=20):
        end = time.time() + seconds
        while time.time() < end:
            if found := [e for e in engine.store.events() if e["type"] == type]:
                return found[-1]
            time.sleep(0.02)
        self.fail(f"no {type} within {seconds}s")

    def test_builds_the_calculator_and_cleans_up(self):
        e = self.engine()
        run, t = self.start(e)
        t.join(60)
        self.assertEqual(e.store.status(run), "done", e.store.events()[-1])
        oks = [x["body"]["ok"] for x in e.store.events() if x["type"] == "tool.result"]
        self.assertEqual(oks, [True, True, False, True, True, True], "the bug is found, then fixed")
        self.assertEqual(containers(self.home), [])

    def test_owners_check_overrides_the_agents(self):
        e = self.engine([[use("finish", summary="s", check="true")]])
        run, t = self.start(e, check="test -f wanted")
        self.until(e, "tool.result")
        self.assertEqual(e.store.status(run), "open", "a false claim is refused")
        e.kill()
        t.join(10)
        self.assertFalse(t.is_alive())

    def test_the_agent_can_stop_honestly(self):
        e = self.engine([[use("stuck", reason="it needs a password", need="another way in")]])
        run, t = self.start(e)
        t.join(20)
        self.assertEqual(e.store.status(run), "failed")
        self.assertIn("needs a password", e.store.events()[-1]["body"]["reason"])

    def test_kill_interrupts_a_running_command(self):
        e = self.engine([[use("run", command="touch started; sleep 60; touch finished")]])
        run, t = self.start(e)
        self.until(e, "tool.start")
        work = self.home / "work" / f"run-{run}"
        while not (work / "started").exists():
            time.sleep(0.02)
        began = time.time()
        e.kill(run)
        t.join(10)
        self.assertLess(time.time() - began, 5)
        self.assertFalse(t.is_alive())
        self.assertEqual(containers(self.home), [])
        self.assertFalse((work / "finished").exists())

    def test_kill_lets_go_of_a_model_that_hangs(self):
        class Hangs(Scripted):
            def call(self, *a):
                time.sleep(30)
        e = self.engine(model=Hangs())
        _, t = self.start(e)
        self.until(e, "model.request")
        e.kill()
        t.join(5)
        self.assertFalse(t.is_alive())

    def test_kill_command_works_from_another_process(self):
        e = self.engine([[use("run", command="sleep 60")]])
        run, t = self.start(e)
        self.until(e, "tool.start")
        subprocess.run([sys.executable, "-m", "perpetual", "--home", self.home, "kill"], check=True, capture_output=True)
        t.join(10)
        self.assertFalse(t.is_alive())
        self.assertEqual((e.store.status(run), e.store.engaged()), ("stopped", True))
        self.assertEqual(containers(self.home), [])

    def test_waits_when_the_cap_is_reached(self):
        model = Priced([[use("run", command="true")]], reserve=1.0, cost=0.9)
        e = self.engine(model=model, cap=2.0)
        _, t = self.start(e)
        self.until(e, "budget.wait")
        self.assertEqual(model.calls, 2)    # 0.9 + 1.0 fits under 2.0; 1.8 + 1.0 does not
        self.assertLessEqual(e.store.spent_today(), 2.0)
        e.kill()
        t.join(5)
        self.assertFalse(t.is_alive())

    def test_gives_up_on_an_agent_that_only_talks(self):
        e = self.engine([[say("I could do that.")]])
        run, t = self.start(e)
        t.join(20)
        self.assertEqual(e.store.status(run), "failed")

    def test_restart_marks_the_run_interrupted_and_removes_its_container(self):
        e = self.engine([[use("run", command="sleep 60")]])
        run, _ = self.start(e)
        self.until(e, "tool.start")
        e._lockfile.close()    # as if the process had died
        again = self.engine([[say("x")]])
        self.assertEqual(again.store.status(run), "interrupted")
        self.assertEqual(containers(self.home), [])

    def test_sandbox_has_no_network_no_keys_and_no_way_out(self):
        os.environ["ANTHROPIC_API_KEY"] = "sk-test-canary"
        self.addCleanup(os.environ.pop, "ANTHROPIC_API_KEY")
        (self.home / "outside").write_text("safe")
        box = sandbox.Sandbox(self.home, 1)
        self.addCleanup(box.remove)
        self.assertNotIn("canary", box.run("env; cat /proc/*/environ")[1])
        self.assertNotEqual(box.run("python3 -c \"import socket; socket.create_connection(('1.1.1.1', 443), 3)\"")[0], 0)
        self.assertNotEqual(box.run("touch /etc/x")[0], 0)
        box.run(f"ln -s {self.home}/outside link")
        box.write("link", "escaped")
        self.assertEqual((self.home / "outside").read_text(), "safe")
        self.assertEqual(box.run("sleep 9", seconds=1)[0], 124)
        self.assertLess(len(box.run("yes")[1]), 25_000)

    def test_server_refuses_other_sites(self):
        e = self.engine([[say("x")]])
        server = make_server(e, 0)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        port = server.server_address[1]

        def post(path, body, **headers):
            c = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
            c.request("POST", path, json.dumps(body), headers)
            return c.getresponse().status
        ours = {"X-Perpetual": "1"}
        self.assertEqual(post("/goal", {"text": "x"}), 403, "no header, as from another site")
        self.assertEqual(post("/goal", {"text": "x"}, Host="evil.example", **ours), 403, "DNS rebinding")
        self.assertEqual(e.store.events(), [])
        self.assertEqual(post("/goal", {"text": "x"}, **ours), 200)
        self.assertEqual(post("/kill", {}, **ours), 200)
        self.assertEqual(post("/goal", {"text": "x"}, **ours), 409)


if __name__ == "__main__":
    unittest.main()

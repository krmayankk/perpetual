"""The rules in spec/Gate.tla, tested against the real store."""
import random
import sqlite3
import tempfile
import threading
import unittest
from pathlib import Path

from perpetual.store import OverBudget, Stopped, Store


class StoreTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.path = Path(self.dir.name) / "events.db"
        self.store = Store(self.path)

    def request(self, run, reserve, cap=5.0, store=None):
        return (store or self.store).gate(run, "engine", "builder", "model.request", reserve, cap)

    def reply(self, run, request, **body):
        self.store.record(run, "builder", "engine", "model.reply", request=request, **body)

    def test_record_cannot_be_changed(self):
        run = self.store.submit("x", None)
        for sql in ("UPDATE events SET type = 'y'", "DELETE FROM events"):
            with self.assertRaises(sqlite3.IntegrityError):
                self.store._db.execute(sql)
        self.assertEqual(self.store.events()[0]["id"], run)

    def test_kill_all_latches_until_release_and_the_dead_stay_dead(self):
        old = self.store.submit("old", None)
        self.store.kill()
        self.assertEqual(self.store.status(old), "stopped")
        with self.assertRaises(Stopped):
            self.store.submit("refused", None)
        self.assertTrue(Store(self.path).engaged(), "survives a restart")
        self.store.release()
        with self.assertRaises(Stopped):
            self.request(old, 0)
        self.request(self.store.submit("new", None), 0)

    def test_killing_one_run_leaves_others_alone(self):
        a, b = self.store.submit("a", None), self.store.submit("b", None)
        self.store.kill(a)
        self.assertEqual(self.store.open_runs(), [b])
        self.assertFalse(self.store.engaged())

    def test_first_ending_wins(self):
        a, b = self.store.submit("a", None), self.store.submit("b", None)
        self.store.kill(a)
        with self.assertRaises(Stopped):
            self.store.gate(a, "engine", "you", "run.done")
        self.store.gate(b, "engine", "you", "run.done")
        self.store.kill()
        self.assertEqual((self.store.status(a), self.store.status(b)), ("stopped", "done"))

    def test_unanswered_calls_count_in_full(self):
        run = self.store.submit("x", None)
        first, _lost, rejected = (self.request(run, 1.5) for _ in range(3))
        self.reply(run, first, cost=0.25)
        self.store.record(run, "engine", "you", "model.error", request=rejected, cost=0)
        self.assertAlmostEqual(self.store.spent_today(), 1.75)
        broken = self.request(run, 1.0)    # failed after it began answering: cost unknown
        self.store.record(run, "engine", "you", "model.error", request=broken)
        self.assertAlmostEqual(self.store.spent_today(), 2.75)

    def test_racing_workers_never_break_the_cap_or_start_after_a_kill(self):
        for seed in range(15):
            rng = random.Random(seed)
            run = self.store.submit("x", None)
            before, cap = self.store.spent_today(), self.store.spent_today() + 3.0
            kill_after = rng.randrange(1, 25)
            stores = [Store(self.path) for _ in range(6)]    # separate connections, like processes

            def worker(store, r):
                for _ in range(8):
                    try:
                        q = self.request(run, 1.0, cap, store)
                        if r.random() < 0.7:
                            store.record(run, "b", "e", "model.reply", request=q, cost=r.random() * 0.4)
                    except OverBudget:
                        continue
                    except Stopped:
                        return

            threads = [threading.Thread(target=worker, args=(s, random.Random(rng.random()))) for s in stores]
            for t in threads:
                t.start()
            while any(t.is_alive() for t in threads) and len(self.store.events(run=run)) < kill_after:
                self.assertLessEqual(self.store.spent_today(), cap + 1e-9)
            kill = self.store.kill(run)
            for t in threads:
                t.join()
            late = [e for e in self.store.events(after=kill, run=run) if e["type"] == "model.request"]
            self.assertEqual(late, [], f"seed {seed}")
            self.assertLessEqual(self.store.spent_today(), cap + 1e-9, f"seed {seed}")
            self.assertGreater(self.store.spent_today(), before)


if __name__ == "__main__":
    unittest.main()

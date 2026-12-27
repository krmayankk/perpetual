"""The event record, and the gate every action must pass.

One append-only table is the only state. Everything else (is this run stopped? what has
been spent? what did the agent see?) is computed from it.

`gate` is the code version of `Reserve` in spec/Gate.tla: the kill switch, the budget and
the new event are handled in one SQLite write transaction, so no action can start after a
kill has been recorded.
"""
from __future__ import annotations

import json
import sqlite3
import threading
import time
from contextlib import contextmanager
from pathlib import Path

SCHEMA = """
CREATE TABLE IF NOT EXISTS events (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  time      REAL    NOT NULL,
  run       INTEGER,              -- the id of the goal event that began the run
  sender    TEXT    NOT NULL,     -- you | engine | builder | sandbox
  recipient TEXT    NOT NULL,
  type      TEXT    NOT NULL,
  body      TEXT    NOT NULL      -- JSON
);
CREATE INDEX IF NOT EXISTS by_run  ON events(run, id);
CREATE INDEX IF NOT EXISTS by_type ON events(type, id);
CREATE TRIGGER IF NOT EXISTS no_update BEFORE UPDATE ON events
  BEGIN SELECT RAISE(ABORT, 'events are append-only'); END;
CREATE TRIGGER IF NOT EXISTS no_delete BEFORE DELETE ON events
  BEGIN SELECT RAISE(ABORT, 'events are append-only'); END;
"""

ENDINGS = ("run.done", "run.failed", "run.interrupted")


class Stopped(Exception):
    """The kill switch is on, or the run has already ended."""


class OverBudget(Exception):
    """The action could take today's spending past the cap."""


class Store:
    def __init__(self, path: Path):
        path.parent.mkdir(parents=True, exist_ok=True)
        self._lock = threading.RLock()
        self._db = sqlite3.connect(path, isolation_level=None, check_same_thread=False, timeout=30)
        self._db.execute("PRAGMA journal_mode=WAL")
        self._db.executescript(SCHEMA)

    @contextmanager
    def _write(self):
        """One write at a time, across threads (lock) and processes (BEGIN IMMEDIATE)."""
        with self._lock:
            self._db.execute("BEGIN IMMEDIATE")
            try:
                yield
                self._db.execute("COMMIT")
            except BaseException:
                self._db.execute("ROLLBACK")
                raise

    def _query(self, sql: str, args=()) -> list[tuple]:
        with self._lock:
            return self._db.execute(sql, args).fetchall()

    def _insert(self, run, sender, recipient, type, body) -> int:
        return self._db.execute(
            "INSERT INTO events(time, run, sender, recipient, type, body) VALUES (?,?,?,?,?,?)",
            (time.time(), run, sender, recipient, type, json.dumps(body)),
        ).lastrowid

    # --- writing -----------------------------------------------------------------

    def record(self, run, sender, recipient, type, **body) -> int:
        """Record something that has already happened."""
        with self._write():
            return self._insert(run, sender, recipient, type, body)

    def gate(self, run, sender, recipient, type, reserve=0.0, cap=None, **body) -> int:
        """Record that an action is about to start, or refuse it.

        `reserve` is the most the action could cost, in dollars.
        """
        with self._write():
            if self.status(run) != "open":
                raise Stopped
            if reserve and cap is not None and self.spent_today() + reserve > cap:
                raise OverBudget
            return self._insert(run, sender, recipient, type, {**body, "reserve": reserve})

    def submit(self, text: str, check: str | None) -> int:
        """Accept a goal. Its event id is the run id. Refused while the kill switch is on."""
        with self._write():
            if self.engaged():
                raise Stopped
            return self._insert(None, "you", "engine", "goal", {"text": text, "check": check})

    def kill(self, run: int | None = None) -> int:
        """Stop one run, or (with no run) everything, until `release`."""
        return self.record(run, "you", "engine", "kill")

    def release(self) -> int:
        """Allow new goals again. Runs that were killed stay dead."""
        return self.record(None, "you", "engine", "release")

    # --- reading -----------------------------------------------------------------

    def events(self, after=0, run=None, limit=-1) -> list[dict]:
        where, args = "id > ?", [after]
        if run is not None:
            where += " AND (run = ? OR id = ?)"
            args += [run, run]
        rows = self._query(
            f"SELECT id, time, run, sender, recipient, type, body FROM events "
            f"WHERE {where} ORDER BY id LIMIT ?", (*args, limit))
        keys = ("id", "time", "run", "sender", "recipient", "type")
        return [{**dict(zip(keys, r)), "body": json.loads(r[6])} for r in rows]

    def engaged(self) -> bool:
        rows = self._query("SELECT type FROM events WHERE (type = 'kill' AND run IS NULL) "
                           "OR type = 'release' ORDER BY id DESC LIMIT 1")
        return bool(rows) and rows[0][0] == "kill"

    def status(self, run: int) -> str:
        """`open`, `stopped`, or how the run ended. The first ending wins, for good."""
        rows = self._query(
            "SELECT type FROM events WHERE id > ? AND ("
            "  (run = ? AND type IN ('kill', 'run.done', 'run.failed', 'run.interrupted'))"
            "  OR (run IS NULL AND type = 'kill')) ORDER BY id LIMIT 1", (run, run))
        if not rows:
            return "open"
        return "stopped" if rows[0][0] == "kill" else rows[0][0].removeprefix("run.")

    def open_runs(self) -> list[int]:
        return [r for (r,) in self._query("SELECT id FROM events WHERE type = 'goal' ORDER BY id")
                if self.status(r) == "open"]

    def spent_today(self) -> float:
        """Known costs, plus the full reservation of every call that has not reported back.

        A call lost to a crash or a kill may still be billed, so it is counted at its worst case.
        """
        midnight = time.mktime((*time.localtime()[:3], 0, 0, 0, 0, 0, -1))
        rows = self._query(
            "SELECT COALESCE(json_extract(a.body, '$.cost'), json_extract(q.body, '$.reserve')) "
            "FROM events q LEFT JOIN events a ON a.run = q.run AND a.id > q.id "
            "  AND a.type IN ('model.reply', 'model.error') "
            "  AND json_extract(a.body, '$.request') = q.id "
            "WHERE q.type = 'model.request' AND q.time >= ?", (midnight,))
        return sum(cost for (cost,) in rows)

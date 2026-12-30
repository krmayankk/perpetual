-- The event log and the current state live side by side and change in the same transaction.
CREATE TABLE IF NOT EXISTS event (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT,
  id         TEXT NOT NULL UNIQUE,
  type       TEXT NOT NULL,
  schema_ver INTEGER NOT NULL DEFAULT 1,
  at         TEXT NOT NULL,
  actor      TEXT NOT NULL,           -- human | controller | an agent's name
  recipient  TEXT NOT NULL,
  goal       INTEGER,
  task       INTEGER,
  run        INTEGER,
  cause      TEXT REFERENCES event(id),
  body       TEXT NOT NULL CHECK (json_valid(body))
);
CREATE TRIGGER IF NOT EXISTS event_no_update BEFORE UPDATE ON event
  BEGIN SELECT RAISE(ABORT, 'events are append-only'); END;
CREATE TRIGGER IF NOT EXISTS event_no_delete BEFORE DELETE ON event
  BEGIN SELECT RAISE(ABORT, 'events are append-only'); END;

-- One row per outside request already handled, so a repeat changes nothing.
CREATE TABLE IF NOT EXISTS inbox (
  source      TEXT NOT NULL,
  external_id TEXT NOT NULL,
  event       TEXT NOT NULL REFERENCES event(id),
  PRIMARY KEY (source, external_id)
);

CREATE TABLE IF NOT EXISTS switch (only_row INTEGER PRIMARY KEY CHECK (only_row = 1), halted INTEGER NOT NULL);
INSERT OR IGNORE INTO switch VALUES (1, 0);

CREATE TABLE IF NOT EXISTS goal (
  id    INTEGER PRIMARY KEY AUTOINCREMENT,
  text  TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'active',
  head  TEXT NOT NULL DEFAULT '',     -- the commit that holds all verified work
  web   TEXT NOT NULL DEFAULT '',     -- sites its planner may have pages from: '' is none, '*' is any
  offer TEXT NOT NULL DEFAULT '',     -- the event with a plan that waits for the owner's OK
  auto  INTEGER NOT NULL DEFAULT 0    -- plans need no OK
);
CREATE TABLE IF NOT EXISTS task (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  goal     INTEGER NOT NULL REFERENCES goal(id),
  kind     TEXT NOT NULL CHECK (kind IN ('plan', 'work', 'ask')),
  title    TEXT NOT NULL,
  proof    TEXT NOT NULL,             -- what must be true for this to be done
  state    TEXT NOT NULL DEFAULT 'ready',
  strikes  INTEGER NOT NULL DEFAULT 0, -- rejections and failed runs so far
  finding  TEXT NOT NULL DEFAULT '',  -- why the last attempt was rejected
  cause    TEXT NOT NULL REFERENCES event(id), -- the event that put it in this state
  checks   TEXT NOT NULL DEFAULT '[]', -- commands that must succeed, fixed when it was planned
  work     TEXT NOT NULL DEFAULT ''    -- the commit that was last handed over
);
CREATE TABLE IF NOT EXISTS task_after (
  task  INTEGER NOT NULL REFERENCES task(id),
  after INTEGER NOT NULL REFERENCES task(id),
  PRIMARY KEY (task, after)
);
CREATE TABLE IF NOT EXISTS run (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  task    INTEGER NOT NULL REFERENCES task(id),
  agent   TEXT NOT NULL,
  role    TEXT NOT NULL,
  state   TEXT NOT NULL DEFAULT 'running',
  fence   INTEGER NOT NULL,
  started TEXT NOT NULL REFERENCES event(id),
  pid     INTEGER NOT NULL DEFAULT 0, -- shown to people; processes are found by their tag
  base    TEXT NOT NULL DEFAULT ''    -- the goal's head when the run began
);
CREATE TABLE IF NOT EXISTS lease (
  task    INTEGER PRIMARY KEY REFERENCES task(id),
  run     INTEGER REFERENCES run(id), -- NULL when nobody holds it
  fence   INTEGER NOT NULL,           -- only ever grows
  expires INTEGER NOT NULL            -- unix milliseconds
);

-- The most that may ever be spent with this data. Only the owner changes it.
CREATE TABLE IF NOT EXISTS budget (only_row INTEGER PRIMARY KEY CHECK (only_row = 1), micros INTEGER NOT NULL CHECK (micros >= 0));
INSERT OR IGNORE INTO budget VALUES (1, 0);

-- One row per model call. The most it could cost is set aside before it is sent, and replaced by the
-- real cost afterwards. If we crash in between, the larger number stays.
CREATE TABLE IF NOT EXISTS spend (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  run     INTEGER NOT NULL REFERENCES run(id),
  micros  INTEGER NOT NULL CHECK (micros >= 0), -- millionths of a dollar
  settled INTEGER NOT NULL DEFAULT 0
);

-- Where a goal's files were published, by its owner.
CREATE TABLE IF NOT EXISTS publication (
  goal    INTEGER PRIMARY KEY REFERENCES goal(id),
  repo    TEXT NOT NULL,             -- owner/name
  private INTEGER NOT NULL,
  head    TEXT NOT NULL,             -- the goal's head at that time
  pushed  TEXT NOT NULL              -- the commit that was sent
);

-- Every legal state change. The database refuses the rest, whoever asks.
CREATE TABLE IF NOT EXISTS legal (what TEXT, old TEXT, new TEXT, PRIMARY KEY (what, old, new));
INSERT OR IGNORE INTO legal VALUES
  ('goal', 'active', 'achieved'), ('goal', 'active', 'stopped'),
  ('goal', 'achieved', 'active'),  -- the owner wants to change it
  ('task', 'ready', 'leased'),
  ('task', 'leased', 'ready'),     ('task', 'leased', 'submitted'), ('task', 'leased', 'blocked'),
  ('task', 'leased', 'verified'),  -- a plan: it is checked as it is recorded
  ('task', 'submitted', 'verifying'),
  ('task', 'verifying', 'submitted'), ('task', 'verifying', 'verified'),
  ('task', 'verifying', 'ready'),  ('task', 'verifying', 'blocked'),
  ('task', 'ready', 'abandoned'),  ('task', 'leased', 'abandoned'), ('task', 'submitted', 'abandoned'),
  ('task', 'verifying', 'abandoned'), ('task', 'blocked', 'abandoned'),
  ('task', 'submitted', 'ready'),   -- the plan changed
  ('task', 'blocked', 'ready'),    ('task', 'blocked', 'submitted'), -- the owner answered
  ('run', 'running', 'succeeded'), ('run', 'running', 'failed'),
  ('run', 'running', 'cancelled'), ('run', 'running', 'lost'), ('run', 'running', 'stuck');
CREATE TRIGGER IF NOT EXISTS goal_legal BEFORE UPDATE OF state ON goal
  WHEN NOT EXISTS (SELECT 1 FROM legal WHERE what = 'goal' AND old = OLD.state AND new = NEW.state)
  BEGIN SELECT RAISE(ABORT, 'illegal goal transition'); END;
CREATE TRIGGER IF NOT EXISTS task_legal BEFORE UPDATE OF state ON task
  WHEN NOT EXISTS (SELECT 1 FROM legal WHERE what = 'task' AND old = OLD.state AND new = NEW.state)
  BEGIN SELECT RAISE(ABORT, 'illegal task transition'); END;
CREATE TRIGGER IF NOT EXISTS run_legal BEFORE UPDATE OF state ON run
  WHEN NOT EXISTS (SELECT 1 FROM legal WHERE what = 'run' AND old = OLD.state AND new = NEW.state)
  BEGIN SELECT RAISE(ABORT, 'illegal run transition'); END;
CREATE TRIGGER IF NOT EXISTS fence_grows BEFORE UPDATE OF fence ON lease WHEN NEW.fence < OLD.fence
  BEGIN SELECT RAISE(ABORT, 'a fence cannot go back'); END;

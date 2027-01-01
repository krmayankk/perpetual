// Package store holds the harness's state and its history.
//
// Every exported method is one SQLite transaction that changes state and records the event
// explaining the change, or does neither. spec/Lease.tla models the lease rules.
package store

import (
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/krmayankk/perpetual/internal/fetch"
	"github.com/krmayankk/perpetual/internal/project"
	"modernc.org/sqlite" // pure Go, so the harness stays one static binary
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed schema.sql
var schema string

// Rules go to every agent with every task. They ask; the sandbox, the checks and the kill switch enforce.
//
//go:embed rules.md
var Rules string

const (
	maxStrikes = 3  // then the task waits for a person
	maxTasks   = 50 // in one plan
	maxChecks  = 20 // for one task
	maxReply   = 20_000
	maxFiles   = 100 // named in one event

	// MaxLooks is how often the planner of one goal may ask for web pages.
	MaxLooks = 3
)

var (
	ErrHalted  = errors.New("the kill switch is on")
	ErrStale   = errors.New("this run no longer holds its task")
	ErrInvalid = errors.New("not acceptable")
	ErrGone    = errors.New("no such open goal or run")
)

// Event is one line of history.
type Event struct {
	Seq       int64           `json:"seq"`
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	At        string          `json:"at"`
	Actor     string          `json:"actor"`
	Recipient string          `json:"to"`
	Goal      int64           `json:"goal,omitempty"`
	Task      int64           `json:"task,omitempty"`
	Run       int64           `json:"run,omitempty"`
	Cause     string          `json:"cause,omitempty"`
	Body      json.RawMessage `json:"body"`
}

type Store struct {
	db   *sql.DB
	Home string // absolute
	Live Live   // not stored

	asked programs
}

func Open(home string) (*Store, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.Join(home, "perpetual.db") +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)" +
		"&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// The first to open new data switches it to WAL, and SQLite does not make others wait for that, whatever the timeout.
	_, err = db.Exec(schema)
	for busy, end := (*sqlite.Error)(nil), time.Now().Add(10*time.Second); errors.As(err, &busy) && busy.Code()&0xff == sqlite3.SQLITE_BUSY && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
		_, err = db.Exec(schema)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	// Data from older versions.
	for _, c := range [][2]string{{"goal", "head TEXT NOT NULL DEFAULT ''"}, {"task", "checks TEXT NOT NULL DEFAULT '[]'"},
		{"task", "work TEXT NOT NULL DEFAULT ''"}, {"run", "base TEXT NOT NULL DEFAULT ''"}, {"goal", "web TEXT NOT NULL DEFAULT ''"},
		{"goal", "offer TEXT NOT NULL DEFAULT ''"}, {"goal", "auto INTEGER NOT NULL DEFAULT 0"}} {
		var have bool
		name, _, _ := strings.Cut(c[1], " ")
		err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, c[0], name).Scan(&have)
		if err == nil && !have {
			_, err = db.Exec(`ALTER TABLE ` + c[0] + ` ADD COLUMN ` + c[1])
		}
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := allowQuestions(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, Home: home}, nil
}

// allowQuestions lets older data hold tasks of the kind "ask". SQLite cannot change a CHECK, so the table
// is made again, the way https://sqlite.org/lang_altertable.html describes.
func allowQuestions(db *sql.DB) error {
	const old = `CHECK (kind IN ('plan', 'work'))`
	var made string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'task'`).Scan(&made); err != nil || !strings.Contains(made, old) {
		return err
	}
	_, columns, _ := strings.Cut(strings.Replace(made, old, `CHECK (kind IN ('plan', 'work', 'ask'))`, 1), "(")
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil { // does nothing inside a transaction
		return err
	}
	defer db.Exec(`PRAGMA foreign_keys = ON`)
	t, err := db.Begin()
	if err != nil {
		return err
	}
	defer t.Rollback()
	for _, step := range []string{`CREATE TABLE task_new (` + columns, `INSERT INTO task_new SELECT * FROM task`, `DROP TABLE task`, `ALTER TABLE task_new RENAME TO task`} {
		if _, err := t.Exec(step); err != nil {
			return err
		}
	}
	var broken int
	if err := t.QueryRow(`SELECT count(*) FROM pragma_foreign_key_check`).Scan(&broken); err != nil || broken > 0 {
		return errors.Join(err, fmt.Errorf("could not update the data: %d broken references", broken))
	}
	if _, err := t.Exec(schema); err != nil { // the rules on the table went with it
		return err
	}
	return t.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

// tx carries the first error, so a sequence of steps can be written without checking each one.
type tx struct {
	*sql.Tx
	err error
}

func (s *Store) write(fn func(t *tx) error) error {
	raw, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer raw.Rollback() // does nothing after a commit
	t := &tx{Tx: raw}
	if err := fn(t); err != nil {
		return err
	}
	if t.err != nil {
		return t.err
	}
	return raw.Commit()
}

func (t *tx) do(query string, args ...any) {
	if t.err == nil {
		_, t.err = t.Exec(query, args...)
	}
}

// get scans one row. It reports false if there is none.
func (t *tx) get(query string, args []any, into ...any) bool {
	if t.err != nil {
		return false
	}
	err := t.QueryRow(query, args...).Scan(into...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.err = err
	}
	return err == nil
}

func (t *tx) list(query string, args ...any) (ids []int64) {
	if t.err != nil {
		return nil
	}
	rows, err := t.Query(query, args...)
	if err != nil {
		t.err = err
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.err = err
			return nil
		}
		ids = append(ids, id)
	}
	t.err = rows.Err()
	return ids
}

type body map[string]any

func null(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func (t *tx) emit(e Event, b body) string {
	raw := make([]byte, 8)
	rand.Read(raw)
	e.ID = "e_" + hex.EncodeToString(raw)
	text, err := json.Marshal(b)
	if err != nil && t.err == nil {
		t.err = err
	}
	var cause any
	if e.Cause != "" {
		cause = e.Cause
	}
	t.do(`INSERT INTO event (id, type, at, actor, recipient, goal, task, run, cause, body)
	      VALUES (?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.Type, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), e.Actor, e.Recipient,
		null(e.Goal), null(e.Task), null(e.Run), cause, string(text))
	return e.ID
}

// --- what people ask for --------------------------------------------------------------

// Request identifies something asked from outside, so that asking twice counts once.
type Request struct{ Source, ID string }

// once runs fn unless this request was already handled. fn returns the event it recorded.
func (s *Store) once(r Request, fn func(t *tx) (string, error)) error {
	return s.write(func(t *tx) error {
		var seen string
		if t.get(`SELECT event FROM inbox WHERE source = ? AND external_id = ?`, []any{r.Source, r.ID}, &seen) {
			return nil
		}
		event, err := fn(t)
		if err != nil {
			return err
		}
		t.do(`INSERT INTO inbox VALUES (?,?,?)`, r.Source, r.ID, event)
		return nil
	})
}

func (t *tx) halted() (on bool) {
	t.get(`SELECT halted FROM switch`, nil, &on)
	return on
}

// AddGoal accepts a goal and its first task: working out a plan. Work starts as soon as there is one. Its
// planner may have public pages from the sites, where "*" is any site and none means no web at all.
func (s *Store) AddGoal(r Request, text string, sites ...string) error {
	return s.addGoal(r, text, true, sites)
}

// DiscussGoal does the same, but no work starts before the owner has accepted the plan.
func (s *Store) DiscussGoal(r Request, text string, sites ...string) error {
	return s.addGoal(r, text, false, sites)
}

func (s *Store) addGoal(r Request, text string, auto bool, sites []string) error {
	return s.once(r, func(t *tx) (string, error) {
		if t.halted() {
			return "", ErrHalted
		}
		if text == "" {
			return "", fmt.Errorf("%w: a goal needs some text", ErrInvalid)
		}
		var goal int64
		web := strings.Join(sites, ",")
		t.get(`INSERT INTO goal (text, web, auto) VALUES (?, ?, ?) RETURNING id`, []any{text, web, auto}, &goal)
		event := t.emit(Event{Type: "goal.added", Actor: "human", Recipient: "controller", Goal: goal}, body{"text": text, "web": web, "auto": auto})
		t.addTask(goal, "plan", Draft{Title: "Plan the work", Proof: "Every task has one outcome and a way to prove it"}, event, nil)
		return event, nil
	})
}

// AddNote passes guidance to the agents that work on the goal, now and later, or only on one of its tasks.
func (s *Store) AddNote(r Request, goal, task int64, text string) error {
	return s.once(r, func(t *tx) (string, error) {
		var state string
		if !t.get(`SELECT state FROM goal WHERE id = ?`, []any{goal}, &state) || state != "active" {
			return "", ErrGone
		}
		if text == "" {
			return "", fmt.Errorf("%w: the note is empty", ErrInvalid)
		}
		if task != 0 && !t.get(`SELECT state FROM task WHERE id = ? AND goal = ? AND kind <> 'ask' AND state NOT IN ('verified', 'abandoned')`, []any{task, goal}, &state) {
			return "", fmt.Errorf("%w: this step is finished", ErrGone)
		}
		return t.emit(Event{Type: "note", Actor: "human", Recipient: "controller", Goal: goal, Task: task}, body{"text": text}), nil
	})
}

// Note is guidance for an agent that is at work already.
type Note struct {
	Seq  int64  `json:"-"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Notes returns what the owner has said about a task since event number after.
func (s *Store) Notes(goal, task, after int64) (notes []Note, err error) {
	rows, err := s.db.Query(`SELECT seq, id, json_extract(body, '$.text') FROM event
	                         WHERE seq > ? AND goal = ? AND (type = 'note' AND coalesce(task, 0) IN (0, ?) OR type = 'revise' AND task = ?) ORDER BY seq`, after, goal, task, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.Seq, &n.ID, &n.Text); err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	return notes, rows.Err()
}

// Ask puts a question about a goal to the guide. Any goal will do, also one that has ended.
func (s *Store) Ask(r Request, goal int64, text string) error { return s.ask(r, goal, text, false) }

// Say is for words of any kind. The guide answers them, or passes them on as they are to whoever can do something about
// them, so that the owner need not know who that is.
func (s *Store) Say(r Request, goal int64, text string) error { return s.ask(r, goal, text, true) }

func (s *Store) ask(r Request, goal int64, text string, route bool) error {
	return s.once(r, func(t *tx) (string, error) {
		if t.halted() {
			return "", ErrHalted
		}
		var state string
		if !t.get(`SELECT state FROM goal WHERE id = ?`, []any{goal}, &state) {
			return "", ErrGone
		}
		if text == "" {
			return "", fmt.Errorf("%w: the question is empty", ErrInvalid)
		}
		event := t.emit(Event{Type: "ask", Actor: "human", Recipient: "guide", Goal: goal}, body{"text": text, "route": route})
		t.addTask(goal, "ask", Draft{Title: "Answer your question", Proof: text}, event, nil)
		return event, nil
	})
}

// pass gives the owner's message to someone else. The guide says to whom, but cannot change a word of it, and can do
// this only with a message for which the owner left that open.
func (t *tx) pass(h holding, to, cause string) error {
	if to == "" {
		return nil
	}
	var text, state string
	var route bool
	t.get(`SELECT json_extract(e.body, '$.text'), coalesce(json_extract(e.body, '$.route'), 0) FROM event e JOIN event a ON a.cause = e.id
	       WHERE a.task = ? AND a.type = 'task.added'`, []any{h.task}, &text, &route)
	t.get(`SELECT state FROM goal WHERE id = ?`, []any{h.goal}, &state)
	switch {
	case !route || state == "stopped":
		return fmt.Errorf("%w: this message cannot be passed on", ErrInvalid)
	case to == "accept" && t.get(`SELECT 1 FROM goal WHERE id = ? AND state = 'active' AND offer <> ''`, []any{h.goal}, new(int)):
	case to == "step" && state == "active" && len(t.questions(h.goal)) > 0:
	case to == "planner":
		t.wish(h.goal, text, cause)
	case to == "workers" && state == "active":
		t.emit(Event{Type: "note", Actor: "human", Recipient: "controller", Goal: h.goal, Cause: cause}, body{"text": text})
	default:
		return fmt.Errorf("%w: a message cannot be passed on to %q", ErrInvalid, to)
	}
	return t.err
}

// questions are the events with which steps stopped to ask the owner, as far as they still wait.
func (t *tx) questions(goal int64) (ids []string) {
	for _, task := range t.list(`SELECT id FROM task WHERE goal = ? AND kind <> 'ask' AND state = 'blocked' ORDER BY id`, goal) {
		var id string
		t.get(`SELECT cause FROM task WHERE id = ?`, []any{task}, &id)
		ids = append(ids, id)
	}
	return ids
}

// Answer gives the owner's guidance on a blocked task and puts it back to work.
func (s *Store) Answer(r Request, task int64, text string) error {
	return s.AnswerTo(r, task, "", text)
}

// AnswerTo answers the question that the owner has seen. If the step asks another by now, the answer does not count.
func (s *Store) AnswerTo(r Request, task int64, question, text string) error {
	return s.once(r, func(t *tx) (string, error) {
		if question != "" && !t.get(`SELECT 1 FROM task WHERE id = ? AND state = 'blocked' AND cause = ?`, []any{task, question}, new(int)) {
			return "", fmt.Errorf("%w: this question is no longer open", ErrGone)
		}
		return t.answer(task, text)
	})
}

func (t *tx) answer(task int64, text string) (string, error) {
	var goal int64
	var state, role, ended string
	if !t.get(`SELECT t.goal, t.state, r.role, r.state FROM task t JOIN run r ON r.task = t.id
		           WHERE t.id = ? ORDER BY r.id DESC LIMIT 1`, []any{task}, &goal, &state, &role, &ended) || state != "blocked" {
		return "", ErrGone
	}
	if text == "" {
		return "", fmt.Errorf("%w: the answer is empty", ErrInvalid)
	}
	back := roles[role].from
	if ended == "succeeded" { // the verifier did its job and rejected the work, so the work is redone
		back = "ready"
	}
	event := t.emit(Event{Type: "answer", Actor: "human", Recipient: "controller", Goal: goal, Task: task},
		body{"text": text, "state": back})
	t.do(`UPDATE task SET state = ?, strikes = 0, cause = ? WHERE id = ?`, back, event, task)
	return event, nil
}

// Kill stops one goal, or everything if goal is 0. When it returns, nothing in scope can start
// or have a result accepted. The caller must then end the processes.
func (s *Store) Kill(r Request, goal int64) error {
	return s.once(r, func(t *tx) (string, error) {
		event := t.emit(Event{Type: "kill", Actor: "human", Recipient: "controller", Goal: goal}, body{})
		if goal == 0 {
			t.do(`UPDATE switch SET halted = 1`)
		}
		// A goal that has ended may still have a question being answered.
		goals := t.list(`SELECT id FROM goal g WHERE (? = 0 OR id = ?) AND (state = 'active' OR EXISTS
		                 (SELECT 1 FROM task WHERE goal = g.id AND state NOT IN ('verified', 'abandoned')))`, goal, goal)
		if goal != 0 && len(goals) == 0 {
			return "", ErrGone
		}
		for _, g := range goals {
			for _, run := range t.list(`SELECT r.id FROM run r JOIN task t ON t.id = r.task
			                            WHERE t.goal = ? AND r.state = 'running'`, g) {
				t.endRun(run, "cancelled", "stopped by you", event)
			}
			t.do(`UPDATE lease SET run = NULL, fence = fence + 1
			      WHERE run IS NOT NULL AND task IN (SELECT id FROM task WHERE goal = ?)`, g)
			for _, task := range t.list(`SELECT id FROM task WHERE goal = ? AND kind = 'ask' AND state NOT IN ('verified', 'abandoned')`, g) {
				t.emit(Event{Type: "task.stopped", Actor: "controller", Recipient: "human", Goal: g, Task: task, Cause: event}, body{"state": "abandoned"})
			}
			t.do(`UPDATE task SET state = 'abandoned', cause = ?
			      WHERE goal = ? AND state NOT IN ('verified', 'abandoned')`, event, g)
			var state string
			if t.get(`SELECT state FROM goal WHERE id = ?`, []any{g}, &state); state != "active" {
				continue
			}
			// What was finished before stays finished. Only the change to it ends.
			state = "stopped"
			t.get(`SELECT 'achieved' FROM event WHERE goal = ? AND type = 'goal.achieved' LIMIT 1`, []any{g}, &state)
			t.do(`UPDATE goal SET state = ?, offer = '' WHERE id = ?`, state, g)
			t.emit(Event{Type: "goal.stopped", Actor: "controller", Recipient: "human", Goal: g, Cause: event}, body{"state": state})
		}
		return event, nil
	})
}

// Release lets new goals in again. Whatever was stopped stays stopped.
func (s *Store) Release(r Request) error {
	return s.once(r, func(t *tx) (string, error) {
		t.do(`UPDATE switch SET halted = 0`)
		return t.emit(Event{Type: "release", Actor: "human", Recipient: "controller"}, body{}), nil
	})
}

// --- handing out work ------------------------------------------------------------------

// Brief is everything an agent is told. An agent has no other way to learn about the project.
type Brief struct {
	Role    string    `json:"role"`
	Goal    string    `json:"goal"`
	Task    string    `json:"task"`
	Proof   string    `json:"proof"`
	Checks  []Command `json:"checks,omitempty"` // how it will be judged
	Keep    []Command `json:"keep,omitempty"`   // checks of finished tasks, which must still pass
	Attempt int64     `json:"attempt"`
	Resume  []string  `json:"resume,omitempty"`  // worker: the copy holds unfinished work, and this is what was last said about it
	Finding string    `json:"finding,omitempty"` // why the last attempt was rejected
	Notes   []string  `json:"notes,omitempty"`   // guidance from the owner
	Web     string    `json:"web,omitempty"`     // planner: the sites it may have pages from
	Looked  int       `json:"looked,omitempty"`  // planner: how often it has asked for pages
	Rules   string    `json:"rules"`
	Until   string    `json:"until,omitempty"` // when its time is up, by the clock of its sandbox

	// For a planner that changes a plan.
	Steps string   `json:"steps,omitempty"` // the accepted plan, and how far it is
	Offer string   `json:"offer,omitempty"` // the last plan it proposed, if that was not accepted
	Talk  []string `json:"talk,omitempty"`  // what it and the owner said about the plan, oldest first

	// For the guide.
	Question string   `json:"question,omitempty"`
	Program  *Program `json:"program,omitempty"` // guide: answer this instead, and know nothing else
	Route    bool     `json:"route,omitempty"`   // guide: it may pass the question on
	Status   string   `json:"status,omitempty"`  // how the goal is going
	Earlier  []string `json:"earlier,omitempty"` // the last questions and answers
}

// Grant is a run that has been given a task.
type Grant struct {
	Run, Task, Fence, Goal int64
	Brief                  Brief
	Head                   string // the commit that holds all verified work, or ""
	Work                   string // the commit last handed over for this task, or ""
	Noted                  int64  // the newest event when it was given out: later notes are not in the brief
}

// What each role picks up, and the state that shows it has. A task is ready when all it builds
// on is verified.
var roles = map[string]struct{ from, to, kind string }{
	"planner":  {"ready", "leased", "plan"},
	"worker":   {"ready", "leased", "work"},
	"verifier": {"submitted", "verifying", "work"},
	"guide":    {"ready", "leased", "ask"},
}

// Next gives the agent a task to do, or nil if there is none for its role. Goals take turns.
func (s *Store) Next(agent, role string, ttl time.Duration) (grant *Grant, err error) {
	want, ok := roles[role]
	if !ok {
		return nil, fmt.Errorf("%w: unknown role %q", ErrInvalid, role)
	}
	err = s.write(func(t *tx) error {
		if t.halted() {
			return nil
		}
		var g Grant
		var goal, strikes int64
		var cause, checks string
		if !t.get(`SELECT t.id, t.goal, g.text, t.title, t.proof, t.finding, t.strikes, t.cause, t.checks, t.work, g.head
		           FROM task t JOIN goal g ON g.id = t.goal
		           WHERE (g.state = 'active' OR t.kind = 'ask') AND t.kind = ? AND t.state = ?
		             AND NOT EXISTS (SELECT 1 FROM task_after a JOIN task b ON b.id = a.after
		                             WHERE a.task = t.id AND b.state <> 'verified')
		           ORDER BY (SELECT count(*) FROM run r JOIN task o ON o.id = r.task
		                     WHERE o.goal = t.goal AND r.state = 'running'), t.id
		           LIMIT 1`, []any{want.kind, want.from},
			&g.Task, &goal, &g.Brief.Goal, &g.Brief.Task, &g.Brief.Proof, &g.Brief.Finding, &strikes, &cause, &checks, &g.Work, &g.Head) {
			return nil
		}
		if err := json.Unmarshal([]byte(checks), &g.Brief.Checks); err != nil {
			return err
		}
		g.Goal = goal
		if want.kind == "work" {
			gone, seen := t.replaced(goal, g.Task), map[string]bool{}
			for _, c := range g.Brief.Checks {
				seen[c.Run] = true
			}
			for _, id := range t.list(`SELECT id FROM task WHERE goal = ? AND kind = 'work' AND state = 'verified' ORDER BY id`, goal) {
				var earlier []Command
				t.get(`SELECT checks FROM task WHERE id = ?`, []any{id}, &checks)
				if err := json.Unmarshal([]byte(checks), &earlier); err != nil {
					return err
				}
				for _, c := range earlier {
					if key := (Replaced{Step: stepKey(id), Check: c.Name}); !gone[key] && !seen[c.Run] { // the same command need not run twice
						g.Brief.Keep, seen[c.Run] = append(g.Brief.Keep, c), true
					}
				}
			}
		}
		g.Brief.Role, g.Brief.Attempt, g.Brief.Rules = role, strikes+1, Rules
		if role == "planner" {
			t.get(`SELECT web FROM goal WHERE id = ?`, []any{goal}, &g.Brief.Web)
			t.get(`SELECT count(*) FROM event WHERE goal = ? AND type = 'look'`, []any{goal}, &g.Brief.Looked)
			g.Brief.Steps, g.Brief.Offer, g.Brief.Talk = t.steps(goal), t.lastOffer(goal), t.talk(goal)
		}
		program := g.Brief.Task == programTitle && role == "guide"
		if role == "guide" && !program {
			g.Brief.Question, g.Brief.Proof = g.Brief.Proof, ""
			g.Brief.Status = t.status(goal)
			var title string
			if title, g.Work = t.unfinished(goal); g.Work != "" {
				g.Brief.Status += fmt.Sprintf("The folder you are in holds the unfinished files of %q, so not all in it is checked.\n", title)
			}
			t.get(`SELECT coalesce(json_extract(e.body, '$.route'), 0) FROM event e JOIN event a ON a.cause = e.id WHERE a.task = ? AND a.type = 'task.added'`, []any{g.Task}, &g.Brief.Route)
			g.Brief.Earlier = t.earlier(goal, g.Task)
		}
		if role == "worker" && g.Work != "" {
			g.Brief.Resume = t.resume(g.Task)
		}
		if role == "verifier" {
			g.Brief.Finding = "" // judge the work, not its history
		}
		for _, id := range t.list(`SELECT seq FROM event WHERE goal = ? AND (type = 'note' AND coalesce(task, 0) IN (0, ?) OR type = 'answer' AND task = ?)
		                            ORDER BY seq`, goal, g.Task, g.Task) {
			var note string
			t.get(`SELECT json_extract(body, '$.text') FROM event WHERE seq = ?`, []any{id}, &note)
			g.Brief.Notes = append(g.Brief.Notes, note)
		}
		t.get(`SELECT max(seq) FROM event`, nil, &g.Noted)
		t.get(`INSERT INTO lease VALUES (?, NULL, 1, 0)
		       ON CONFLICT (task) DO UPDATE SET fence = fence + 1 RETURNING fence`, []any{g.Task}, &g.Fence)
		t.get(`SELECT coalesce(max(id), 0) + 1 FROM run`, nil, &g.Run)
		event := t.emit(Event{Type: "run.started", Actor: "controller", Recipient: agent,
			Goal: goal, Task: g.Task, Run: g.Run, Cause: cause}, body{"brief": g.Brief, "fence": g.Fence})
		t.do(`INSERT INTO run (id, task, agent, role, fence, started, base) VALUES (?,?,?,?,?,?,?)`,
			g.Run, g.Task, agent, role, g.Fence, event, g.Head)
		t.do(`UPDATE lease SET run = ?, expires = ? WHERE task = ?`, g.Run, time.Now().Add(ttl).UnixMilli(), g.Task)
		t.do(`UPDATE task SET state = ?, cause = ? WHERE id = ?`, want.to, event, g.Task)
		if program {
			if g.Brief.Program = s.asked.of(g.Task); g.Brief.Program == nil { // after the brief was recorded, which does not need it
				g.Brief.Program = &Program{} // it has gone, and must not be taken for a question of the owner's
			}
		}
		grant = &g
		return nil
	})
	if err != nil {
		return nil, err
	}
	return grant, nil
}

// Attach records which process a run is. If the run was stopped meanwhile it returns ErrStale,
// and the process must not be told to begin.
func (s *Store) Attach(g *Grant, pid int) error {
	return s.write(func(t *tx) error {
		if _, err := t.held(g.Run, g.Fence); err != nil {
			return err
		}
		t.do(`UPDATE run SET pid = ? WHERE id = ?`, pid, g.Run)
		return nil
	})
}

// Renew keeps a live run's lease. ErrStale means the run has lost its task and must end.
func (s *Store) Renew(run, fence int64, ttl time.Duration) error {
	return s.write(func(t *tx) error {
		h, err := t.held(run, fence)
		if err != nil {
			return err
		}
		t.do(`UPDATE lease SET expires = ? WHERE task = ?`, time.Now().Add(ttl).UnixMilli(), h.task)
		return nil
	})
}

type holding struct {
	goal, task           int64
	agent, role, started string
}

// held proves that the run still holds its task. Every write on behalf of a run starts here.
func (t *tx) held(run, fence int64) (h holding, err error) {
	if !t.get(`SELECT t.goal, t.id, r.agent, r.role, r.started
	           FROM run r JOIN lease l ON l.run = r.id AND l.fence = r.fence JOIN task t ON t.id = r.task
	           WHERE r.id = ? AND r.fence = ? AND r.state = 'running' AND l.expires > ?`,
		[]any{run, fence, time.Now().UnixMilli()}, &h.goal, &h.task, &h.agent, &h.role, &h.started) {
		if t.err != nil {
			return h, t.err
		}
		return h, ErrStale
	}
	return h, nil
}

// --- what agents report ------------------------------------------------------------------

// Report is one message from an agent. It is untrusted: the role decides what it may contain.
type Report struct {
	Type    string   `json:"type"` // progress | output | saved | heard | stuck | look | plan | handoff | verdict | reply
	Text    string   `json:"text,omitempty"`
	Call    string   `json:"call,omitempty"`    // progress, output: which command the output belongs to
	To      string   `json:"to,omitempty"`      // reply: who the owner's message is for, if not you: planner | workers | accept | step
	What    string   `json:"what,omitempty"`    // live: what it is writing. This is shown and not stored
	Doing   string   `json:"doing,omitempty"`   // live: which program is at work in the command
	Command string   `json:"command,omitempty"` // progress: the whole command, when Text is a shorter version
	Failed  bool     `json:"failed,omitempty"`  // output: the command did not succeed
	Note    string   `json:"note,omitempty"`    // heard: which note it has read. Text is its answer, or empty
	URLs    []string `json:"urls,omitempty"`    // look: pages the planner wants to read first
	Tasks   []Draft  `json:"tasks,omitempty"`   // plan: every step, or the new and changed ones if there is a plan already
	Drop    []string `json:"drop,omitempty"`    // plan: keys of steps that are no longer wanted
	Asks    []Choice `json:"asks,omitempty"`    // plan: what the owner may want otherwise
	About   *About   `json:"about,omitempty"`   // plan
	Changed string   `json:"changed,omitempty"` // handoff
	Patch   []byte   `json:"patch,omitempty"`   // handoff, saved: every change to the files
	Risk    string   `json:"risk,omitempty"`    // handoff
	Fault   string   `json:"fault,omitempty"`   // handoff: something else that is wrong, which it left alone
	Pass    bool     `json:"pass,omitempty"`    // verdict
	Checks  []Check  `json:"checks,omitempty"`  // verdict

	// stuck: a question for the owner, who should be able to answer it in seconds. Text says why.
	Problem   string `json:"problem,omitempty"`   // what is in the way, as a headline
	Need      string `json:"need,omitempty"`      // the question
	Recommend string `json:"recommend,omitempty"` // the answer it would give itself, ready to be sent
	Details   string `json:"details,omitempty"`   // the rest, for who wants it

	// The commit that was handed over, or that was checked. We fill this in: an agent cannot.
	Work  string           `json:"-"`
	Files []project.Change `json:"-"` // saved: what is in it
}

// question keeps what the owner reads first short, whatever the agent wrote. What does not fit goes to the details.
func (r Report) question() body {
	details := strings.TrimSpace(r.Details)
	short := func(s string, most int) string {
		if c := cut(s, most); c != strings.TrimSpace(s) {
			details = strings.TrimSpace(s + "\n\n" + details)
			return c
		}
		return strings.TrimSpace(s)
	}
	recommend := strings.TrimSpace(r.Recommend)
	if len([]rune(recommend)) > 600 { // it is sent as it is, so half of it will not do
		details, recommend = strings.TrimSpace("Recommended: "+recommend+"\n\n"+details), ""
	}
	return body{"problem": short(r.Problem, 100), "text": short(r.Text, 300), "need": short(r.Need, 300), "recommend": recommend, "details": details}
}

// About explains a plan to its owner, who may know nothing about the subject.
type About struct {
	Name  string `json:"name"`
	What  string `json:"what"`  // what they will get
	Helps string `json:"helps"` // what it is good for, and for whom
	Story string `json:"story"` // a small example from real life
	Try   string `json:"try"`   // how they will use it when it is done
}

type Draft struct {
	Key    string    `json:"key"`
	Title  string    `json:"title"`
	Plain  string    `json:"plain,omitempty"` // what it adds, for the owner
	Proof  string    `json:"proof"`           // for the worker
	Checks []Command `json:"checks"`          // for the verifier: the same, as commands
	After  []string  `json:"after,omitempty"` // keys of tasks listed earlier

	// Old checks that cannot hold any more once this is done. Only the owner can agree to that.
	Replaces []Replaced `json:"replaces,omitempty"`
}

// Replaced is a check of a finished step that a later step makes untrue on purpose.
type Replaced struct {
	Step  string `json:"step"` // its key
	Check string `json:"check"`
	Why   string `json:"why"` // for the owner
}

// Command is a check that can be run: it passes if the command, run in the project's top folder, succeeds.
type Command struct {
	Name string `json:"name"`
	Run  string `json:"run"`
}

type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Output string `json:"output"`
}

// How much of a command, and of its output, is kept.
const maxOutput = 5000

// Accept applies a report. done is true if it was the run's result, which ends the run.
func (s *Store) Accept(run, fence int64, r Report) (done bool, err error) {
	err = s.write(func(t *tx) error {
		h, err := t.held(run, fence)
		if err != nil {
			return err
		}
		e := Event{Type: r.Type, Actor: h.agent, Recipient: "controller", Goal: h.goal, Task: h.task, Run: run, Cause: h.started}
		switch {
		case r.Type == "progress":
			b := body{"text": r.Text}
			if r.Command != "" {
				b["call"], b["command"] = r.Call, cut(r.Command, maxOutput)
			}
			t.emit(e, b)
			return nil
		case r.Type == "output":
			// For whoever is watching. Nothing is decided by it, and it is cut again here because agents are not trusted.
			t.emit(e, body{"call": r.Call, "text": cut(r.Text, maxOutput), "failed": r.Failed})
			return nil
		case r.Type == "heard" && (h.role == "worker" || h.role == "planner"):
			var seq int64
			if !t.get(`SELECT seq FROM event WHERE id = ? AND goal = ? AND (type = 'note' AND coalesce(task, 0) IN (0, ?) OR type = 'revise' AND task = ?)`, []any{r.Note, h.goal, h.task, h.task}, &seq) {
				return fmt.Errorf("%w: there is no such note", ErrInvalid)
			}
			e.Recipient, e.Cause = "human", r.Note
			t.emit(e, body{"text": cut(r.Text, 500)})
			return nil
		case r.Type == "saved" && h.role == "worker":
			// Unfinished. Nobody checks it, but if this run is cut off, the next one starts from it.
			t.emit(e, body{"work": r.Work, "files": r.Files[:min(len(r.Files), maxFiles)], "count": len(r.Files)})
			t.do(`UPDATE task SET work = ? WHERE id = ?`, r.Work, h.task)
			return nil
		case r.Type == "stuck":
			// Every role may stop honestly. If claiming success were the only way out, agents would claim it.
			if r.Text == "" || r.Need == "" {
				return fmt.Errorf("%w: say what is in the way and what you need", ErrInvalid)
			}
			q := r.question()
			event := t.emit(e, q)
			t.endRun(run, "stuck", "", event)
			if r.To == "planner" && h.role == "worker" {
				t.clash(h.goal, h.task, event, r.Text+"\n"+r.Need+"\n"+r.Recommend+"\n"+r.Details, q)
			} else {
				t.block(h.goal, h.task, event, q)
			}
		case r.Type == "look" && h.role == "planner":
			// Recorded, and counted, before anything is downloaded. Saved ends the run.
			var web string
			var looked int
			t.get(`SELECT web FROM goal WHERE id = ?`, []any{h.goal}, &web)
			t.get(`SELECT count(*) FROM event WHERE goal = ? AND type = 'look'`, []any{h.goal}, &looked)
			if web == "" || looked >= MaxLooks || len(r.URLs) == 0 || len(r.URLs) > fetch.Most {
				return fmt.Errorf("%w: a planner may ask for 1 to %d pages, %d times, if you let the goal use the web", ErrInvalid, fetch.Most, MaxLooks)
			}
			t.emit(e, body{"text": r.Text, "urls": r.URLs})
			return nil
		case r.Type == "plan" && h.role == "planner":
			err = t.plan(e, h, r)
		case r.Type == "handoff" && h.role == "worker":
			if r.Work == "" {
				return fmt.Errorf("%w: a handover needs changed files", ErrInvalid)
			}
			event := t.emit(e, body{"text": r.Text, "changed": r.Changed, "risk": r.Risk, "fault": cut(r.Fault, 600), "work": r.Work})
			t.do(`UPDATE task SET work = ? WHERE id = ?`, r.Work, h.task)
			t.settle(h.task, "submitted", event)
			t.endRun(run, "succeeded", "", event)
		case r.Type == "reply" && h.role == "guide":
			if strings.TrimSpace(r.Text) == "" || len(r.Text) > maxReply {
				return fmt.Errorf("%w: an answer has 1 to %d characters", ErrInvalid, maxReply)
			}
			e.Recipient = "human"
			said := body{"text": r.Text, "to": r.To}
			switch r.To { // the owner's word is then needed once more, as a button, because a guide can misunderstand
			case "accept":
				var offer string
				t.get(`SELECT offer FROM goal WHERE id = ?`, []any{h.goal}, &offer)
				said["offer"] = offer
			case "step":
				said["questions"] = t.questions(h.goal)
			}
			event := t.emit(e, said)
			t.settle(h.task, "verified", event)
			t.endRun(run, "succeeded", "", event)
			err = t.pass(h, r.To, event)
		case r.Type == "verdict" && h.role == "verifier":
			err = t.verdict(e, h, r)
		default:
			err = fmt.Errorf("%w: a %s cannot send %q", ErrInvalid, h.role, r.Type)
		}
		done = err == nil
		return err
	})
	return done && err == nil, err
}

// Saved ends a planner's run with the pages it asked for. They are in the project at commit head, and
// the planner starts again with them.
func (s *Store) Saved(g *Grant, head string, pages []fetch.Page) error {
	return s.write(func(t *tx) error {
		h, err := t.held(g.Run, g.Fence)
		if err != nil {
			return err
		}
		event := t.emit(Event{Type: "pages.saved", Actor: "controller", Recipient: h.agent, Goal: h.goal, Task: h.task, Run: g.Run, Cause: h.started},
			body{"pages": pages, "head": head, "state": "ready"})
		t.do(`UPDATE goal SET head = ? WHERE id = ?`, head, h.goal)
		t.settle(h.task, "ready", event)
		t.endRun(g.Run, "succeeded", "", event)
		return nil
	})
}

// Pages lists every page saved for a goal so far.
func (s *Store) Pages(goal int64) (pages []fetch.Page, err error) {
	rows, err := s.db.Query(`SELECT body FROM event WHERE goal = ? AND type = 'pages.saved' ORDER BY seq`, goal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var b struct{ Pages []fetch.Page }
		if err = rows.Scan(&raw); err == nil {
			err = json.Unmarshal(raw, &b)
		}
		if err != nil {
			return nil, err
		}
		pages = append(pages, b.Pages...)
	}
	return pages, rows.Err()
}

func (t *tx) addTask(goal int64, kind string, d Draft, cause string, after []int64) (id int64) {
	if d.Checks == nil {
		d.Checks = []Command{}
	}
	checks, _ := json.Marshal(d.Checks)
	t.get(`INSERT INTO task (goal, kind, title, proof, cause, checks) VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
		[]any{goal, kind, d.Title, d.Proof, cause, string(checks)}, &id)
	for _, a := range after {
		t.do(`INSERT OR IGNORE INTO task_after VALUES (?, ?)`, id, a)
	}
	t.emit(Event{Type: "task.added", Actor: "controller", Recipient: "human", Goal: goal, Task: id, Cause: cause},
		body{"kind": kind, "title": d.Title, "plain": d.Plain, "proof": d.Proof, "checks": d.Checks, "after": after, "replaces": d.Replaces})
	return id
}

func (t *tx) verdict(e Event, h holding, r Report) error {
	if len(r.Checks) == 0 {
		return fmt.Errorf("%w: a verdict needs at least one check", ErrInvalid)
	}
	finding, pass := "", true
	for _, c := range r.Checks {
		if !c.OK {
			pass = false
			finding += c.Name + ": " + c.Output + "\n"
		}
	}
	if pass != r.Pass {
		return fmt.Errorf("%w: the verdict does not match its checks", ErrInvalid)
	}
	if pass && r.Work == "" {
		return fmt.Errorf("%w: it is not clear what was checked", ErrInvalid)
	}
	event := t.emit(e, body{"text": r.Text, "pass": pass, "checks": r.Checks, "work": r.Work})
	t.endRun(e.Run, "succeeded", "", event)
	if !pass {
		t.do(`UPDATE task SET finding = ? WHERE id = ?`, finding, h.task)
		if again := t.sameOldCheck(h.task, event, r.Checks); again != "" {
			t.clash(h.goal, h.task, event, finding, Report{Problem: "An older check keeps failing", Text: fmt.Sprintf("%q belongs to a finished step, and has failed twice here. Perhaps the two cannot both be true.", again),
				Need: "What should be done about it?", Details: finding}.question())
			return nil
		}
		t.strike(h.goal, h.task, "ready", event, finding)
		return nil
	}
	// What was checked is the work on top of the head of that time. If the head has moved, nobody
	// has checked the two together.
	var moved bool
	t.get(`SELECT g.head <> r.base FROM run r JOIN goal g ON g.id = ? WHERE r.id = ?`, []any{h.goal, e.Run}, &moved)
	if moved {
		back := t.emit(Event{Type: "task.returned", Actor: "controller", Recipient: "controller", Goal: h.goal, Task: h.task, Cause: event},
			body{"why": "other work was finished meanwhile, so check them together", "state": "submitted"})
		t.settle(h.task, "submitted", back)
		return nil
	}
	t.do(`UPDATE goal SET head = ? WHERE id = ?`, r.Work, h.goal)
	t.settle(h.task, "verified", event)
	t.emit(Event{Type: "task.verified", Actor: "controller", Recipient: "human", Goal: h.goal, Task: h.task, Cause: event}, body{"head": r.Work})
	t.finish(h.goal, event)
	return nil
}

// settle moves a task on and frees its lease. The fence stays, so the old holder is locked out.
func (t *tx) settle(task int64, state, cause string) {
	t.do(`UPDATE task SET state = ?, cause = ? WHERE id = ?`, state, cause, task)
	t.do(`UPDATE lease SET run = NULL WHERE task = ?`, task)
}

func (t *tx) endRun(run int64, state, why, cause string) {
	t.do(`UPDATE run SET state = ? WHERE id = ?`, state, run)
	var agent string
	var goal, task int64
	t.get(`SELECT r.agent, t.goal, t.id FROM run r JOIN task t ON t.id = r.task WHERE r.id = ?`, []any{run}, &agent, &goal, &task)
	t.emit(Event{Type: "run.ended", Actor: "controller", Recipient: agent, Goal: goal, Task: task, Run: run, Cause: cause},
		body{"state": state, "why": why})
}

// Clashed ends a verifier's run whose work changes the same lines as other work that was finished
// first. That is nobody's failure: the worker does it again on the current files.
func (s *Store) Clashed(g *Grant, files []string) error {
	return s.write(func(t *tx) error {
		h, err := t.held(g.Run, g.Fence)
		if err != nil {
			return err
		}
		why := "Other work that was finished first changed the same lines, in " + strings.Join(files, ", ") +
			". Your copy has that work but not yours. Do the task again on top of it."
		t.endRun(g.Run, "lost", why, h.started)
		event := t.emit(Event{Type: "task.returned", Actor: "controller", Recipient: "controller", Goal: h.goal, Task: h.task, Cause: h.started},
			body{"why": why, "state": "ready"})
		t.do(`UPDATE task SET finding = ?, work = '' WHERE id = ?`, why, h.task)
		t.settle(h.task, "ready", event)
		return nil
	})
}

// Publication says where a goal's files are on GitHub, and which version.
type Publication struct {
	Repo    string `json:"repo"`
	Private bool   `json:"private"`
	Head    string `json:"head"`
	Pushed  string `json:"-"`
}

// Publication returns nil if the goal is on this computer only.
func (s *Store) Publication(goal int64) (*Publication, error) {
	var p Publication
	err := s.db.QueryRow(`SELECT repo, private, head, pushed FROM publication WHERE goal = ?`, goal).Scan(&p.Repo, &p.Private, &p.Head, &p.Pushed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

// Published records that the owner publishes a goal's files: first with done false, before they are sent,
// so that after a crash we know which commit GitHub may have.
func (s *Store) Published(goal int64, p Publication, done bool) error {
	return s.write(func(t *tx) error {
		t.do(`INSERT INTO publication VALUES (?,?,?,?,?) ON CONFLICT (goal) DO UPDATE SET head = excluded.head, pushed = excluded.pushed`,
			goal, p.Repo, p.Private, p.Head, p.Pushed)
		kind := "publishing"
		if done {
			kind = "published"
		}
		t.emit(Event{Type: kind, Actor: "human", Recipient: "controller", Goal: goal}, body{"repo": p.Repo, "private": p.Private, "head": p.Head})
		return nil
	})
}

// Heads lists the commit that holds the verified work of each goal that has any.
func (s *Store) Heads() (map[int64]string, error) {
	rows, err := s.db.Query(`SELECT id, head FROM goal WHERE head <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var head string
		if err := rows.Scan(&id, &head); err != nil {
			return nil, err
		}
		out[id] = head
	}
	return out, rows.Err()
}

// Commit returns what a goal has verified so far, or with a task, the latest files of that task.
func (s *Store) Commit(goal, task int64) (commit string, err error) {
	err = s.db.QueryRow(`SELECT CASE WHEN ? = 0 THEN head ELSE (SELECT work FROM task WHERE id = ? AND goal = goal.id) END FROM goal WHERE id = ?`,
		task, task, goal).Scan(&commit)
	if err != nil {
		return "", fmt.Errorf("%w: there is no such goal or task", ErrGone)
	}
	return commit, nil
}

// Late is how a run ends when its time is up. It is recorded as failed, but it says nothing against the work.
const Late = "late"

// lastStrike says whether one more failure would make the task wait for a person.
func (t *tx) lastStrike(task int64) bool {
	return t.get(`SELECT 1 FROM task WHERE id = ? AND strikes + 1 >= ?`, []any{task, maxStrikes}, new(int))
}

// late lets a new worker carry on with the files of one whose time is up. That is no failure, so it is not a strike.
// But it costs money, so after a few times in a row the owner decides.
func (t *tx) late(goal, task int64, cause, why string) {
	times := 1
	t.get(`SELECT count(*) + 1 FROM event WHERE task = ? AND type = 'task.returned' AND json_extract(body, '$.late') > 0
	       AND seq > (SELECT max(seq) FROM event WHERE task = ? AND type IN ('task.added', 'task.changed', 'answer'))`, []any{task, task}, &times)
	if times < maxStrikes {
		event := t.emit(Event{Type: "task.returned", Actor: "controller", Recipient: "controller", Goal: goal, Task: task, Cause: cause},
			body{"why": why, "late": times, "state": "ready"})
		t.settle(task, "ready", event)
		return
	}
	t.block(goal, task, cause, Report{Problem: "it needs more time", Text: fmt.Sprintf("No check has failed. The time for one try was up %d times in a row, and all files are kept.", times),
		Need: "Should they keep going?", Recommend: KeepGoing, Details: why}.question())
}

// KeepGoing is the answer that the page offers when a step needs more time.
const KeepGoing = "Keep going from where you stopped. Do not improve what already works. Run each check once, and hand in as soon as they pass."

// strike sends a task back after a failure, or to a person after too many.
func (t *tx) strike(goal, task int64, back, cause, why string) {
	if t.dropProgram(goal, task, cause, why) {
		return
	}
	var strikes int64
	t.get(`UPDATE task SET strikes = strikes + 1 WHERE id = ? RETURNING strikes`, []any{task}, &strikes)
	if strikes >= maxStrikes {
		t.block(goal, task, cause, Report{Problem: fmt.Sprintf("It failed %d times", strikes), Text: "Agents tried this step again and again, and it still does not pass.",
			Need: "What should they do differently?", Details: why}.question())
		return
	}
	event := t.emit(Event{Type: "task.returned", Actor: "controller", Recipient: "controller", Goal: goal, Task: task, Cause: cause},
		body{"why": why, "strikes": strikes, "state": back})
	t.settle(task, back, event)
}

// sameOldCheck returns a check of a finished step that failed now and the time before, if the owner said nothing in between.
func (t *tx) sameOldCheck(task int64, verdict string, now []Check) string {
	var raw, before string
	t.get(`SELECT checks FROM task WHERE id = ?`, []any{task}, &raw)
	var own []Command
	json.Unmarshal([]byte(raw), &own)
	if !t.get(`SELECT body FROM event WHERE task = ? AND type = 'verdict' AND id <> ? AND seq > (SELECT max(seq) FROM event WHERE task = ? AND type IN ('task.added', 'task.changed', 'answer'))
	           ORDER BY seq DESC LIMIT 1`, []any{task, verdict, task}, &before) {
		return ""
	}
	var b struct{ Checks []Check }
	json.Unmarshal([]byte(before), &b)
	failed := map[string]bool{}
	for i, c := range b.Checks {
		failed[c.Name] = failed[c.Name] || i >= len(own) && !c.OK
	}
	for i, c := range now {
		if i >= len(own) && !c.OK && failed[c.Name] {
			return c.Name
		}
	}
	return ""
}

// clash is for a step that cannot be finished as it was planned. More tries would only cost money, and no answer to the
// worker can help, because neither of them can change a check. So the planner proposes what to change, and the owner
// decides. If that did not help the first time, the owner is asked at once.
func (t *tx) clash(goal, task int64, cause, why string, q body) {
	var before int
	t.get(`SELECT count(*) FROM event WHERE goal = ? AND task = ? AND type = 'task.blocked' AND json_extract(body, '$.planner')
	         AND seq > (SELECT coalesce(max(seq), 0) FROM event WHERE goal = ? AND actor = 'human' AND type IN ('answer', 'plan.accepted', 'revise', 'goal.added'))`, []any{goal, task, goal}, &before)
	if before > 0 {
		t.block(goal, task, cause, q)
		return
	}
	q["planner"] = true
	t.block(goal, task, cause, q)
	t.revise(goal, "controller", fmt.Sprintf("%s cannot be finished as it is planned:\n%s\nPropose the smallest change that solves this. Either change this step so that both can be true, or, if the older check is no longer right, let this step replace it. Change nothing else.",
		stepKey(task), cut(why, 4000)), cause)
}

// replaced lists the checks that finished steps, and this one, make untrue on purpose.
func (t *tx) replaced(goal, task int64) map[Replaced]bool {
	gone := map[Replaced]bool{}
	for _, id := range t.list(`SELECT id FROM task WHERE goal = ? AND kind = 'work' AND (state = 'verified' OR id = ?)`, goal, task) {
		var raw string
		t.get(`SELECT body FROM event WHERE task = ? AND type IN ('task.added', 'task.changed') ORDER BY seq DESC LIMIT 1`, []any{id}, &raw)
		var b struct{ Replaces []Replaced }
		json.Unmarshal([]byte(raw), &b)
		for _, r := range b.Replaces {
			gone[Replaced{Step: r.Step, Check: r.Check}] = true
		}
	}
	return gone
}

// block hands a task to the owner. Everything else carries on.
func (t *tx) block(goal, task int64, cause string, question body) {
	if t.dropProgram(goal, task, cause, fmt.Sprint(question["problem"], ". ", question["details"])) {
		return
	}
	question["why"], question["state"] = question["text"], "blocked"
	event := t.emit(Event{Type: "task.blocked", Actor: "controller", Recipient: "human", Goal: goal, Task: task, Cause: cause}, question)
	t.settle(task, "blocked", event)
}

// Fail ends a run that gave no usable result. Lost runs were cut off by us, so they do not count
// against the task.
func (s *Store) Fail(run int64, state, why string) error {
	late := state == Late
	if late {
		state = "failed"
	}
	return s.write(func(t *tx) error {
		var goal, task int64
		var role, started string
		if !t.get(`SELECT t.goal, t.id, r.role, r.started FROM run r JOIN task t ON t.id = r.task
		           WHERE r.id = ? AND r.state = 'running'`, []any{run}, &goal, &task, &role, &started) {
			return ErrGone
		}
		t.endRun(run, state, why, started)
		back := roles[role].from
		if strings.Contains(why, ErrBudget.Error()) { // trying again would fail the same way, and it is nobody's fault
			t.block(goal, task, started, Report{Problem: "The budget is used up", Text: "Nothing is wrong with the work, and what was made so far is kept.",
				Need: "How much may be used in all?", Details: why}.question())
			return nil
		}
		if late && role == "worker" {
			t.late(goal, task, started, why)
			return nil
		}
		if late && t.lastStrike(task) { // a planner keeps no files, so its try is lost
			t.block(goal, task, started, Report{Problem: "it needs more time", Text: fmt.Sprintf("The time for one try was up, and this was try %d.", maxStrikes),
				Need: "Should they try again?", Recommend: "Try again, and keep it simpler, so that it fits into the time.", Details: why}.question())
			return nil
		}
		if state == "failed" {
			t.strike(goal, task, back, started, why)
			return nil
		}
		event := t.emit(Event{Type: "task.returned", Actor: "controller", Recipient: "controller", Goal: goal, Task: task,
			Cause: started}, body{"why": why, "state": back})
		t.settle(task, back, event)
		return nil
	})
}

// Refused notes that a run tried to report after losing its task. Nothing else changes.
func (s *Store) Refused(run int64, r Report) error {
	return s.write(func(t *tx) error {
		var h holding
		if !t.get(`SELECT t.goal, t.id, r.agent, r.started FROM run r JOIN task t ON t.id = r.task WHERE r.id = ?`,
			[]any{run}, &h.goal, &h.task, &h.agent, &h.started) {
			return ErrGone
		}
		t.emit(Event{Type: "report.refused", Actor: "controller", Recipient: h.agent, Goal: h.goal, Task: h.task, Run: run,
			Cause: h.started}, body{"was": r.Type, "why": ErrStale.Error()})
		return nil
	})
}

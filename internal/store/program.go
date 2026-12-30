package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Program is a question to the model from a program that the owner runs in their terminal.
type Program struct {
	System string `json:"system"`
	Input  string `json:"input"`
}

const programTitle = "A program in your terminal asks"

const maxProgram = 300_000

// programs holds what they ask, by task. It is not stored: it can be a whole web page, and is of no use after a restart,
// which ends the program as well.
type programs struct{ sync.Map }

func (p *programs) of(task int64) *Program {
	v, _ := p.Load(task)
	q, _ := v.(*Program)
	return q
}

// AskProgram has the guide's seat answer a program, with nothing but what the program sends: no files, no tools and
// nothing about the goal. It counts towards the budget like any other run. A failure is not tried again, because the
// program that waits can do that itself.
func (s *Store) AskProgram(ctx context.Context, goal int64, q Program) (answer string, err error) {
	if strings.TrimSpace(q.Input) == "" || len(q.System)+len(q.Input) > maxProgram {
		return "", fmt.Errorf("%w: a question has 1 to %d characters", ErrInvalid, maxProgram)
	}
	var task int64
	err = s.write(func(t *tx) error {
		if t.halted() {
			return ErrHalted
		}
		var state string
		if !t.get(`SELECT state FROM goal WHERE id = ?`, []any{goal}, &state) || state == "stopped" {
			return ErrGone
		}
		size := fmt.Sprintf("%d characters", len(q.System)+len(q.Input))
		event := t.emit(Event{Type: "program.asked", Actor: "human", Recipient: "guide", Goal: goal}, body{"text": size})
		task = t.addTask(goal, "ask", Draft{Title: programTitle, Proof: size}, event, nil)
		s.asked.Store(task, &q) // before anybody can be given the task
		return t.err
	})
	defer s.asked.Delete(task)
	if err != nil {
		return "", err
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.write(func(t *tx) error { t.dropProgram(goal, task, "", "the program has gone"); return t.err })
			return "", ctx.Err()
		case <-tick.C:
		}
		var state, raw, why string
		if err := s.db.QueryRow(`SELECT t.state, coalesce(json_extract(e.body, '$.text'), ''), coalesce(json_extract(e.body, '$.why'), '') FROM task t JOIN event e ON e.id = t.cause WHERE t.id = ?`, task).Scan(&state, &raw, &why); err != nil {
			return "", err
		}
		switch state {
		case "verified":
			return raw, nil
		case "abandoned":
			if why == "" {
				why = "it was stopped"
			}
			return "", errors.New(why)
		}
	}
}

// DropPrograms ends what programs asked before a restart.
func (s *Store) DropPrograms() error {
	return s.write(func(t *tx) error {
		for _, id := range t.list(`SELECT id FROM task WHERE title = ? AND kind = 'ask' AND state NOT IN ('verified', 'abandoned')`, programTitle) {
			var goal int64
			t.get(`SELECT goal FROM task WHERE id = ?`, []any{id}, &goal)
			t.dropProgram(goal, id, "", "the harness was restarted")
		}
		return t.err
	})
}

// dropProgram ends such a task without an answer. It returns false if the task is another one.
func (t *tx) dropProgram(goal, task int64, cause, why string) bool {
	if !t.get(`SELECT 1 FROM task WHERE id = ? AND kind = 'ask' AND title = ? AND state NOT IN ('verified', 'abandoned')`, []any{task, programTitle}, new(int)) {
		return false
	}
	t.cancel(task, cause)
	event := t.emit(Event{Type: "task.dropped", Actor: "controller", Recipient: "human", Goal: goal, Task: task, Cause: cause}, body{"why": why, "state": "abandoned"})
	t.settle(task, "abandoned", event)
	return true
}

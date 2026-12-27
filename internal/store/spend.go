package store

import (
	"errors"
	"fmt"
)

var ErrBudget = errors.New("the spending limit is reached")

// Usage is what one model call used, as the provider reported it.
type Usage struct {
	Model      string `json:"model"`
	Input      int64  `json:"input"`
	CacheWrite int64  `json:"cache_write"`
	CacheRead  int64  `json:"cache_read"`
	Output     int64  `json:"output"`
	Micros     int64  `json:"micros"` // cost in millionths of a dollar, at list price
	Note       string `json:"note,omitempty"`
}

// Reserve sets aside the most a model call could cost, before it is sent. A run that has been
// stopped gets ErrStale, so a kill also ends its spending. limit covers everything ever spent here.
func (s *Store) Reserve(run, fence, micros, limit int64) (id int64, err error) {
	if micros <= 0 {
		return 0, fmt.Errorf("%w: a model call has a cost", ErrInvalid)
	}
	err = s.write(func(t *tx) error {
		if _, err := t.held(run, fence); err != nil {
			return err
		}
		var spent int64
		t.get(`SELECT coalesce(sum(micros), 0) FROM spend`, nil, &spent)
		if t.err == nil && spent+micros > limit {
			return fmt.Errorf("%w: $%.2f of $%.2f is used or set aside, and this call could cost $%.2f",
				ErrBudget, dollars(spent), dollars(limit), dollars(micros))
		}
		t.get(`INSERT INTO spend (run, micros) VALUES (?, ?) RETURNING id`, []any{run, micros}, &id)
		return nil
	})
	return id, err
}

func dollars(micros int64) float64 { return float64(micros) / 1e6 }

// Settle replaces what was set aside by what the call cost. It counts even if the run was stopped
// meanwhile, because the money is gone either way.
func (s *Store) Settle(id int64, u Usage) error {
	return s.write(func(t *tx) error {
		var goal, task, run int64
		var agent, started string
		if !t.get(`UPDATE spend SET micros = ?, settled = 1 WHERE id = ? AND settled = 0 RETURNING run`, []any{u.Micros, id}, &run) {
			return ErrGone
		}
		t.get(`SELECT t.goal, t.id, r.agent, r.started FROM run r JOIN task t ON t.id = r.task WHERE r.id = ?`,
			[]any{run}, &goal, &task, &agent, &started)
		t.emit(Event{Type: "model.called", Actor: agent, Recipient: "model", Goal: goal, Task: task, Run: run, Cause: started},
			body{"model": u.Model, "input": u.Input, "cache_write": u.CacheWrite, "cache_read": u.CacheRead,
				"output": u.Output, "micros": u.Micros, "note": u.Note})
		return nil
	})
}

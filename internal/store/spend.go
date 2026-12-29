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
// stopped gets ErrStale, so a kill also ends its spending. The budget covers everything ever spent here.
func (s *Store) Reserve(run, fence, micros int64) (id int64, err error) {
	if micros <= 0 {
		return 0, fmt.Errorf("%w: a model call has a cost", ErrInvalid)
	}
	err = s.write(func(t *tx) error {
		if _, err := t.held(run, fence); err != nil {
			return err
		}
		spent, limit := t.spent(), int64(0)
		t.get(`SELECT micros FROM budget`, nil, &limit)
		if t.err == nil && spent+micros > limit {
			return fmt.Errorf("%w: $%.2f of $%.2f is used or set aside, and this call could cost $%.2f",
				ErrBudget, dollars(spent), dollars(limit), dollars(micros))
		}
		t.get(`INSERT INTO spend (run, micros) VALUES (?, ?) RETURNING id`, []any{run, micros}, &id)
		return nil
	})
	return id, err
}

func (t *tx) spent() (micros int64) {
	t.get(`SELECT coalesce(sum(micros), 0) FROM spend`, nil, &micros)
	return micros
}

// Budget is the most that may ever be spent, in millionths of a dollar.
func (s *Store) Budget() (micros int64, err error) {
	return micros, s.db.QueryRow(`SELECT micros FROM budget`).Scan(&micros)
}

const maxBudget = 100_000 * 1e6 // a slip of the finger should not allow more

// SetBudget changes the most that may ever be spent. Tasks that stopped because it was used up go back to
// work. Only the owner's page and start command call this: no report of an agent leads here.
func (s *Store) SetBudget(r Request, micros int64) error {
	return s.once(r, func(t *tx) (string, error) {
		if micros <= 0 || micros > maxBudget {
			return "", fmt.Errorf("%w: a budget is more than $0 and at most $%.0f", ErrInvalid, dollars(maxBudget))
		}
		t.do(`UPDATE budget SET micros = ?`, micros)
		event := t.emit(Event{Type: "budget.set", Actor: "human", Recipient: "controller"}, body{"micros": micros})
		if micros <= t.spent() {
			return event, nil
		}
		for _, task := range t.list(`SELECT t.id FROM task t JOIN event e ON e.id = t.cause WHERE t.state = 'blocked' AND instr(e.body, ?) ORDER BY t.id`, ErrBudget.Error()) {
			if _, err := t.answer(task, "The budget is higher now. Carry on."); err != nil {
				return "", err
			}
		}
		return event, nil
	})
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

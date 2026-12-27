package store

import "time"

// Events returns history after seq, oldest first.
func (s *Store) Events(after int64, limit int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT seq, id, type, at, actor, recipient, coalesce(goal, 0), coalesce(task, 0),
	                                coalesce(run, 0), coalesce(cause, ''), body
	                         FROM event WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var text string
		if err := rows.Scan(&e.Seq, &e.ID, &e.Type, &e.At, &e.Actor, &e.Recipient, &e.Goal, &e.Task, &e.Run, &e.Cause, &text); err != nil {
			return nil, err
		}
		e.Body = []byte(text)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) Halted() (on bool, err error) {
	err = s.db.QueryRow(`SELECT halted FROM switch`).Scan(&on)
	return on, err
}

// Process is a run that had a process when last heard of.
type Process struct {
	Run  int64
	Pid  int
	Born int64
}

// Processes lists runs in the given state that were attached to a process.
func (s *Store) Processes(state string) ([]Process, error) {
	rows, err := s.db.Query(`SELECT id, pid, born FROM run WHERE state = ? AND pid > 0`, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Process
	for rows.Next() {
		var p Process
		if err := rows.Scan(&p.Run, &p.Pid, &p.Born); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Running lists every run believed to be alive, and whether its lease has run out.
func (s *Store) Running() (map[int64]bool, error) {
	rows, err := s.db.Query(`SELECT r.id, coalesce(l.expires <= ?, 1) FROM run r
	                         LEFT JOIN lease l ON l.run = r.id WHERE r.state = 'running'`, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		var expired bool
		if err := rows.Scan(&id, &expired); err != nil {
			return nil, err
		}
		out[id] = expired
	}
	return out, rows.Err()
}

// Snapshot returns the current tables as they are, for the page's State view.
func (s *Store) Snapshot() (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	for name, query := range map[string]string{
		"tasks": `SELECT t.id, t.goal, t.title, t.state, t.strikes, l.fence, r.agent AS holder,
		            CASE WHEN l.run IS NOT NULL THEN max(0, (l.expires - ?) / 1000) END AS lease_seconds,
		            (SELECT group_concat(a.after, ', ') FROM task_after a JOIN task b ON b.id = a.after
		             WHERE a.task = t.id AND b.state <> 'verified') AS waiting_for
		          FROM task t LEFT JOIN lease l ON l.task = t.id LEFT JOIN run r ON r.id = l.run ORDER BY t.id DESC LIMIT 200`,
		"runs":  `SELECT id, task, agent, role, state, fence, pid FROM run WHERE ? ORDER BY id DESC LIMIT 200`,
		"inbox": `SELECT i.source, i.external_id AS request, e.type, e.seq FROM inbox i JOIN event e ON e.id = i.event WHERE ? ORDER BY e.seq DESC LIMIT 200`,
	} {
		rows, err := s.db.Query(query, time.Now().UnixMilli())
		if err != nil {
			return nil, err
		}
		names, _ := rows.Columns()
		list := []map[string]any{}
		for rows.Next() {
			cells, into := make([]any, len(names)), make([]any, len(names))
			for i := range cells {
				into[i] = &cells[i]
			}
			if err := rows.Scan(into...); err != nil {
				rows.Close()
				return nil, err
			}
			row := map[string]any{}
			for i, n := range names {
				row[n] = cells[i]
			}
			list = append(list, row)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		out[name] = list
	}
	return out, nil
}

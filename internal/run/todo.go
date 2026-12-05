package run

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type dueTodo struct {
	id   int64
	text string
}

func (e *Engine) Remind(ctx context.Context, now time.Time) error {
	due, err := e.dueTodos(ctx, now)
	if err != nil {
		return err
	}
	var failed []error
	for _, t := range due {
		if err := e.Notify(ctx, fmt.Sprintf("Todo %d is due: %s", t.id, t.text)); err != nil {
			failed = append(failed, fmt.Errorf("todo %d: %w", t.id, err))
			continue
		}
		if _, err := e.db.Write.ExecContext(ctx, `UPDATE todos SET reminded_at_unix_ms = ? WHERE id = ?`, now.UnixMilli(), t.id); err != nil {
			failed = append(failed, fmt.Errorf("todo %d: %w", t.id, err))
		}
	}
	return errors.Join(failed...)
}

func (e *Engine) dueTodos(ctx context.Context, now time.Time) ([]dueTodo, error) {
	rows, err := e.db.Read.QueryContext(ctx, `SELECT id, text FROM todos
		WHERE due_at_unix_ms <= ? AND done_at_unix_ms IS NULL AND reminded_at_unix_ms IS NULL ORDER BY due_at_unix_ms, id`, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []dueTodo
	for rows.Next() {
		var t dueTodo
		if err := rows.Scan(&t.id, &t.text); err != nil {
			return nil, err
		}
		due = append(due, t)
	}
	return due, rows.Err()
}

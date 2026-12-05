package run

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/budget"
	"github.com/rickdaalhuizen/agentd/internal/provider"
)

func (e *Engine) reserve(ctx context.Context, runID int64, model string, inputBytes int64) (int64, error) {
	price, err := e.price(model)
	if err != nil {
		return 0, err
	}
	worst := budget.Worst(price, inputBytes, maxOutputTokens)
	var taskCap, taskSpent int64
	if err := e.db.Read.QueryRowContext(ctx, `SELECT t.cap_usd_micros, t.spent_usd_micros
		FROM tasks t JOIN runs r ON r.task_id = t.id WHERE r.id = ?`, runID).Scan(&taskCap, &taskSpent); err != nil {
		return 0, err
	}
	if taskSpent+worst > taskCap {
		return 0, fmt.Errorf("%w: the next call can cost up to $%.4f, the task has $%.4f left of its $%.4f cap",
			errBudget, usd(worst), usd(max(taskCap-taskSpent, 0)), usd(taskCap))
	}
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var monthSpent int64
	if err := e.db.Read.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd_micros), 0) FROM usage_calls
		WHERE created_at_unix_ms >= ?`, monthStart.UnixMilli()).Scan(&monthSpent); err != nil {
		return 0, err
	}
	if monthSpent+worst > e.cfg.MonthlyLimitMicros {
		return 0, fmt.Errorf("%w: the next call can cost up to $%.4f, this month has $%.4f left of its $%.4f limit",
			errBudget, usd(worst), usd(max(e.cfg.MonthlyLimitMicros-monthSpent, 0)), usd(e.cfg.MonthlyLimitMicros))
	}
	return worst, nil
}

// price prefers the listed price; a model the list lacks is billed at the owner's custom rates.
func (e *Engine) price(model string) (budget.Price, error) {
	if p, ok := budget.Lookup(model); ok {
		return p, nil
	}
	if e.cfg.CustomPrice == nil {
		return budget.Price{}, fmt.Errorf("no price for model %q: set custom_input_usd_per_m and custom_output_usd_per_m in config.toml", model)
	}
	return *e.cfg.CustomPrice, nil
}

func usd(micros int64) float64 { return float64(micros) / 1_000_000 }

func (e *Engine) recordUsage(ctx context.Context, runID, fence int64, providerName, model string, reserved int64, usage provider.Usage) error {
	if usage == (provider.Usage{}) {
		return nil
	}
	price, err := e.price(model)
	if err != nil {
		return err
	}
	cost := budget.Cost(price, budget.Tokens{Input: usage.InputTokens, CacheRead: usage.CacheReadTokens,
		CacheWrite: usage.CacheWriteTokens, Output: usage.OutputTokens})
	return e.db.Tx(ctx, func(tx *sql.Tx) error {
		inserted, err := tx.ExecContext(ctx, `INSERT INTO usage_calls (run_id, provider, model, input_tokens,
			cache_read_tokens, cache_write_tokens, output_tokens, reserved_usd_micros, cost_usd_micros, created_at_unix_ms)
			SELECT r.id, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM runs r WHERE r.id = ? AND r.fence_token = ?`,
			providerName, model, usage.InputTokens, usage.CacheReadTokens, usage.CacheWriteTokens,
			usage.OutputTokens, reserved, cost, time.Now().UnixMilli(), runID, fence)
		if err != nil {
			return err
		}
		if n, err := inserted.RowsAffected(); err != nil || n == 0 {
			return errors.Join(errStaleFence, err)
		}
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET spent_usd_micros = spent_usd_micros + ?
			WHERE id = (SELECT task_id FROM runs WHERE id = ?)`, cost, runID)
		return err
	})
}

func inputBytes(messages []provider.Message, specs []provider.Tool) int64 {
	n := len(systemPrompt)
	for _, m := range messages {
		n += len(m.Content)
		for _, u := range m.ToolUses {
			n += len(u.Name) + len(u.Input)
		}
		for _, r := range m.ToolResults {
			n += len(r.Content)
		}
	}
	for _, s := range specs {
		n += len(s.Name) + len(s.Description) + len(s.InputSchema)
	}
	return int64(n)
}

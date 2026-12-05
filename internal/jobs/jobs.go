package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/telegram"
	"github.com/rickdaalhuizen/agentd/internal/vault"
)

const (
	tickEvery     = 15 * time.Second
	reconfigEvery = 10 * time.Second
	argsShown     = 600
)

type Bridge struct {
	DB      *store.DB
	Engine  *run.Engine
	Vault   *vault.Vault
	BaseURL string
	ChatID  int64

	mu        sync.Mutex
	submitted map[int64]bool
}

func (b *Bridge) bot(ctx context.Context) (telegram.Bot, bool) {
	bot, ok, err := telegram.Load(ctx, b.DB, b.Vault, b.ChatID, b.BaseURL)
	if err != nil {
		log.Printf("telegram: %v", err)
		return telegram.Bot{}, false
	}
	return bot, ok
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func Schedules(ctx context.Context, engine *run.Engine) {
	for ctx.Err() == nil {
		if _, err := engine.Tick(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("schedules: %v", err)
		}
		if err := engine.Remind(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("todos: %v", err)
		}
		sleep(ctx, tickEvery)
	}
}

func (b *Bridge) Start(ctx context.Context) {
	b.submitted = map[int64]bool{}
	var wg sync.WaitGroup
	wg.Go(func() { b.poll(ctx) })
	wg.Go(func() { b.notify(ctx) })
	wg.Wait()
}

func (b *Bridge) poll(ctx context.Context) {
	for ctx.Err() == nil {
		bot, ok := b.bot(ctx)
		if !ok {
			sleep(ctx, reconfigEvery)
			continue
		}
		if err := b.pollOnce(ctx, bot); err != nil && ctx.Err() == nil {
			log.Printf("%v", err)
			sleep(ctx, reconfigEvery)
		}
	}
}

func (b *Bridge) pollOnce(ctx context.Context, bot telegram.Bot) error {
	offset, err := b.offset(ctx, bot.ChatID)
	if err != nil {
		return err
	}
	updates, next, err := bot.Poll(ctx, offset)
	if err != nil {
		return err
	}
	for _, u := range updates {
		if u.Callback != nil {
			if err := bot.Answer(ctx, *u.Callback, b.decide(ctx, u.Callback.Data)); err != nil {
				log.Printf("%v", err)
			}
		} else {
			b.submit(ctx, bot, u.Text)
		}
	}
	if next == offset {
		return nil
	}
	_, err = b.DB.Write.ExecContext(ctx, `INSERT INTO telegram_state (id, update_offset, allowed_chat_id) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET update_offset = excluded.update_offset, allowed_chat_id = excluded.allowed_chat_id`, next, bot.ChatID)
	return err
}

// An offset saved for another chat id is not reused: a new owner starts from the updates Telegram still holds.
func (b *Bridge) offset(ctx context.Context, chatID int64) (int64, error) {
	var offset int64
	err := b.DB.Read.QueryRowContext(ctx, `SELECT update_offset FROM telegram_state WHERE id = 1 AND allowed_chat_id = ?`, chatID).Scan(&offset)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return offset, err
}

func (b *Bridge) submit(ctx context.Context, bot telegram.Bot, text string) {
	runID, err := b.Engine.Submit(ctx, text)
	if err != nil {
		if err := bot.Send(ctx, "Could not start a run: "+err.Error()); err != nil {
			log.Printf("%v", err)
		}
		return
	}
	b.mu.Lock()
	b.submitted[runID] = true
	b.mu.Unlock()
}

func (b *Bridge) decide(ctx context.Context, data string) string {
	d, err := telegram.ParseDecision(data)
	if err != nil {
		return "Unknown button"
	}
	var hash string
	err = b.DB.Read.QueryRowContext(ctx, `SELECT args_sha256 FROM approvals WHERE id = ?`, d.ApprovalID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !strings.HasPrefix(hash, d.HashPrefix) {
		return "This button does not match the approval"
	}
	if err != nil {
		return "Could not read the approval"
	}
	switch err := b.Engine.Decide(ctx, d.ApprovalID, d.Allow); {
	case err == nil && d.Allow:
		return "Allowed once"
	case err == nil:
		return "Denied"
	case errors.Is(err, run.ErrNotPending):
		return "Already decided or expired"
	default:
		log.Printf("decide: %v", err)
		return "Could not record the decision"
	}
}

// Say sends text to the owner's Telegram chat and fails when no bot is configured.
func (b *Bridge) Say(ctx context.Context, text string) error {
	bot, ok := b.bot(ctx)
	if !ok {
		return errors.New("telegram is not set up")
	}
	return bot.Send(ctx, text)
}

func (b *Bridge) notify(ctx context.Context) {
	var since int64
	if err := b.DB.Read.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM runs`).Scan(&since); err != nil {
		log.Printf("telegram: %v", err)
		return
	}
	asked, reported := map[int64]bool{}, map[int64]bool{}
	for ctx.Err() == nil {
		changed := b.Engine.Changed()
		if bot, ok := b.bot(ctx); ok {
			b.askPending(ctx, bot, asked)
			b.reportFinished(ctx, bot, since, reported)
		}
		select {
		case <-changed:
		case <-time.After(reconfigEvery):
		case <-ctx.Done():
		}
	}
}

func (b *Bridge) askPending(ctx context.Context, bot telegram.Bot, asked map[int64]bool) {
	pending, err := b.Engine.Pending(ctx)
	if err != nil {
		log.Printf("telegram: %v", err)
		return
	}
	for _, a := range pending {
		if asked[a.ID] {
			continue
		}
		var hash string
		if err := b.DB.Read.QueryRowContext(ctx, `SELECT args_sha256 FROM approvals WHERE id = ?`, a.ID).Scan(&hash); err != nil {
			log.Printf("telegram: %v", err)
			continue
		}
		args := string(a.Args)
		if len(args) > argsShown {
			args = args[:argsShown] + "..."
		}
		text := fmt.Sprintf("Run %d wants to call %s (expires in 15 minutes)", a.RunID, a.ToolName)
		if err := bot.AskApproval(ctx, text, args, a.ID, hash); err != nil {
			log.Printf("%v", err)
			continue
		}
		asked[a.ID] = true
	}
}

func (b *Bridge) reportFinished(ctx context.Context, bot telegram.Bot, since int64, reported map[int64]bool) {
	rows, err := b.DB.Read.QueryContext(ctx, `SELECT r.id, r.state, r.task_id, COALESCE(t.schedule_id, 0) FROM runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.id > ? AND r.state IN ('succeeded', 'failed', 'interrupted', 'expired', 'budget_exceeded', 'cancelled') ORDER BY r.id`, since)
	if err != nil {
		log.Printf("telegram: %v", err)
		return
	}
	type finished struct {
		run, task, schedule int64
		state               string
	}
	var list []finished
	for rows.Next() {
		var f finished
		if err := rows.Scan(&f.run, &f.state, &f.task, &f.schedule); err != nil {
			log.Printf("telegram: %v", err)
			rows.Close()
			return
		}
		list = append(list, f)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		log.Printf("telegram: %v", err)
		return
	}
	for _, f := range list {
		b.mu.Lock()
		submitted := b.submitted[f.run]
		b.mu.Unlock()
		if reported[f.run] || !submitted && f.schedule == 0 {
			continue
		}
		text := fmt.Sprintf("Run %d ended: %s", f.run, f.state)
		if f.state == "succeeded" {
			var reply string
			err := b.DB.Read.QueryRowContext(ctx, `SELECT body FROM messages WHERE task_id = ? AND role = 'assistant' ORDER BY id DESC LIMIT 1`, f.task).Scan(&reply)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				log.Printf("telegram: %v", err)
			}
			if reply != "" {
				text = reply
			}
		}
		if f.schedule != 0 {
			text = fmt.Sprintf("Schedule %d: %s", f.schedule, text)
		}
		if err := bot.Send(ctx, text); err != nil {
			log.Printf("%v", err)
			continue
		}
		reported[f.run] = true
	}
}

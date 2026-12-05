package run_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/run"
	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/testkit"
)

func reminderEngine(t *testing.T, sent *notices) (*run.Engine, *store.DB) {
	t.Helper()
	db, v := testkit.Open(t)
	engine := run.New(db, v, testkit.Config(""))
	engine.Notify = sent.notify
	return engine, db
}

func addTodo(t *testing.T, db *store.DB, text string, due time.Time) {
	t.Helper()
	if _, err := db.Write.Exec(`INSERT INTO todos (text, due_at_unix_ms, time_zone, created_at_unix_ms) VALUES (?, ?, 'UTC', 1)`,
		text, due.UnixMilli()); err != nil {
		t.Fatal(err)
	}
}

func remind(t *testing.T, engine *run.Engine, now time.Time) {
	t.Helper()
	if err := engine.Remind(context.Background(), now); err != nil {
		t.Fatalf("Remind: %v", err)
	}
}

func TestATodoIsRemindedOnceAtItsDeadlineWithoutARun(t *testing.T) {
	sent := &notices{}
	engine, db := reminderEngine(t, sent)
	addTodo(t, db, "renew the insurance", noon)

	remind(t, engine, noon.Add(-time.Second))
	if len(sent.sent) != 0 {
		t.Fatalf("sent %q before the deadline", sent.sent)
	}

	remind(t, engine, noon)
	remind(t, engine, noon.Add(15*time.Second))
	if len(sent.sent) != 1 || !strings.Contains(sent.sent[0], "renew the insurance") {
		t.Errorf("notices = %q, want one with the todo text", sent.sent)
	}
	if n := value[int](t, db, `SELECT (SELECT count(*) FROM tasks) + (SELECT count(*) FROM runs)`); n != 0 {
		t.Errorf("a reminder created %d tasks and runs, want 0", n)
	}
}

func TestAFinishedTodoIsNotReminded(t *testing.T) {
	sent := &notices{}
	engine, db := reminderEngine(t, sent)
	addTodo(t, db, "renew the insurance", noon)
	if _, err := db.Write.Exec(`UPDATE todos SET done_at_unix_ms = 1`); err != nil {
		t.Fatal(err)
	}

	remind(t, engine, noon)

	if len(sent.sent) != 0 {
		t.Errorf("notices = %q, want none", sent.sent)
	}
}

func TestAReminderMissedWhileThePhoneWasOffIsStillSent(t *testing.T) {
	sent := &notices{}
	engine, db := reminderEngine(t, sent)
	addTodo(t, db, "renew the insurance", noon)

	remind(t, engine, noon.Add(72*time.Hour))

	if len(sent.sent) != 1 {
		t.Errorf("sent %d reminders, want 1", len(sent.sent))
	}
}

func TestAFailedReminderDoesNotHoldUpTheOthers(t *testing.T) {
	sent := &notices{}
	engine, db := reminderEngine(t, sent)
	addTodo(t, db, "broken", noon.Add(-time.Hour))
	addTodo(t, db, "renew the insurance", noon)
	down := errors.New("telegram is down")
	engine.Notify = func(ctx context.Context, text string) error {
		if strings.Contains(text, "broken") {
			return down
		}
		return sent.notify(ctx, text)
	}

	if err := engine.Remind(context.Background(), noon); !errors.Is(err, down) {
		t.Errorf("Remind = %v, want the send error", err)
	}
	if len(sent.sent) != 1 {
		t.Errorf("sent %d reminders, want the second todo", len(sent.sent))
	}
}

func TestAFailedReminderIsReportedAndSentOnALaterTick(t *testing.T) {
	sent := &notices{err: errors.New("telegram is down")}
	engine, db := reminderEngine(t, sent)
	addTodo(t, db, "renew the insurance", noon)

	if err := engine.Remind(context.Background(), noon); !errors.Is(err, sent.err) {
		t.Fatalf("Remind = %v, want the send error", err)
	}
	sent.err = nil
	remind(t, engine, noon.Add(15*time.Second))

	if len(sent.sent) != 1 {
		t.Errorf("sent %d reminders after the retry, want 1", len(sent.sent))
	}
}

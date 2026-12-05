package tool_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/store"
	"github.com/rickdaalhuizen/agentd/internal/testkit"
	"github.com/rickdaalhuizen/agentd/internal/tool"
)

type listedTodo struct {
	ID   int64
	Text string
	Due  string
}

func openTodos(t *testing.T, db *store.DB) []listedTodo {
	t.Helper()
	var list []listedTodo
	out := call(t, tool.TodoList(db), `{}`)
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("list = %q: %v", out, err)
	}
	if list == nil {
		t.Fatalf("list = %q, want a JSON array", out)
	}
	return list
}

func TestTodoAddKeepsTheDeadlineInTheOwnersTimeZone(t *testing.T) {
	db, _ := testkit.Open(t)

	call(t, tool.TodoAdd(db), `{"text":" renew the insurance ","due":"2099-01-16T10:00","time_zone":"Europe/Brussels"}`)

	var dueMs int64
	if err := db.Read.QueryRow(`SELECT due_at_unix_ms FROM todos`).Scan(&dueMs); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2099, 1, 16, 9, 0, 0, 0, time.UTC); dueMs != want.UnixMilli() {
		t.Errorf("due = %v, want %v", time.UnixMilli(dueMs).UTC(), want)
	}
	list := openTodos(t, db)
	if len(list) != 1 || list[0].Text != "renew the insurance" || list[0].Due != "2099-01-16T10:00:00+01:00" {
		t.Errorf("list = %+v, want the insurance at 10:00 +01:00", list)
	}
}

func TestTodoAddRefusesWhatItCannotRemindOf(t *testing.T) {
	for name, args := range map[string]string{
		"empty text":        `{"text":" ","due":"2099-01-16T10:00","time_zone":"UTC"}`,
		"text over 1000":    `{"text":"` + strings.Repeat("a", 1001) + `","due":"2099-01-16T10:00","time_zone":"UTC"}`,
		"past deadline":     `{"text":"t","due":"2020-01-16T10:00","time_zone":"UTC"}`,
		"no deadline":       `{"text":"t","time_zone":"UTC"}`,
		"date that is none": `{"text":"t","due":"2099-02-30T10:00","time_zone":"UTC"}`,
		"unknown zone":      `{"text":"t","due":"2099-01-16T10:00","time_zone":"Mars/Base"}`,
		"local zone":        `{"text":"t","due":"2099-01-16T10:00","time_zone":"Local"}`,
		"empty zone":        `{"text":"t","due":"2099-01-16T10:00","time_zone":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			db, _ := testkit.Open(t)
			if out := call(t, tool.TodoAdd(db), args); !strings.HasPrefix(out, "refused") {
				t.Errorf("result = %q, want a refusal", out)
			}
			if list := openTodos(t, db); len(list) != 0 {
				t.Errorf("stored %+v, want nothing", list)
			}
		})
	}
}

func TestTodoListPutsTheEarliestDeadlineFirst(t *testing.T) {
	db, _ := testkit.Open(t)
	call(t, tool.TodoAdd(db), `{"text":"later","due":"2099-01-17T10:00","time_zone":"UTC"}`)
	call(t, tool.TodoAdd(db), `{"text":"sooner","due":"2099-01-16T10:00","time_zone":"UTC"}`)

	list := openTodos(t, db)
	if len(list) != 2 || list[0].Text != "sooner" || list[1].Text != "later" {
		t.Errorf("list = %+v, want sooner, later", list)
	}
}

func TestTodoDoneFinishesOnlyTheNamedOpenTodo(t *testing.T) {
	db, _ := testkit.Open(t)
	call(t, tool.TodoAdd(db), `{"text":"a","due":"2099-01-16T10:00","time_zone":"UTC"}`)
	call(t, tool.TodoAdd(db), `{"text":"b","due":"2099-01-17T10:00","time_zone":"UTC"}`)

	call(t, tool.TodoDone(db), `{"id":1}`)

	if list := openTodos(t, db); len(list) != 1 || list[0].Text != "b" {
		t.Errorf("list = %+v, want only b", list)
	}
	for _, args := range []string{`{"id":1}`, `{"id":99}`} {
		if out := call(t, tool.TodoDone(db), args); !strings.HasPrefix(out, "refused") {
			t.Errorf("todo_done %s = %q, want a refusal", args, out)
		}
	}
}

func TestChangingTodosNeedsApprovalAndListingDoesNot(t *testing.T) {
	db, _ := testkit.Open(t)
	for _, tl := range []tool.Tool{tool.TodoAdd(db), tool.TodoDone(db)} {
		if tl.Effect != tool.SideEffecting {
			t.Errorf("%s runs without an approval", tl.Name)
		}
	}
	if tool.TodoList(db).Effect != tool.ReadOnly {
		t.Error("todo_list asks for an approval")
	}
}

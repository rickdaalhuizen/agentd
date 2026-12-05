package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rickdaalhuizen/agentd/internal/store"
)

const maxTodoChars = 1000

func TodoAdd(db *store.DB) Tool {
	return Tool{
		Name: "todo_add",
		Description: "Saves a todo with a deadline. The owner gets one Telegram message at the deadline. " +
			"For a relative deadline such as tomorrow, call clock_now first and convert its UTC time to the owner's time zone.",
		Schema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"at most 1000 characters"},` +
			`"due":{"type":"string","description":"local date and time in time_zone, for example 2027-01-15T10:00"},` +
			`"time_zone":{"type":"string","description":"IANA name, for example Europe/Brussels"}},"required":["text","due","time_zone"]}`),
		Effect: SideEffecting,
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Text, Due string
				TimeZone  string `json:"time_zone"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return refused("the arguments do not match the schema")
			}
			in.Text = strings.TrimSpace(in.Text)
			if in.Text == "" {
				return refused("the text is empty")
			}
			if utf8.RuneCountInString(in.Text) > maxTodoChars {
				return refused("the text is longer than %d characters", maxTodoChars)
			}
			zone, err := time.LoadLocation(in.TimeZone)
			if err != nil || in.TimeZone == "" || in.TimeZone == "Local" {
				return refused("%q is not an IANA time zone", in.TimeZone)
			}
			due, err := time.ParseInLocation("2006-01-02T15:04", in.Due, zone)
			if err != nil {
				return refused("due %q is not a date and time like 2027-01-15T10:00", in.Due)
			}
			now := time.Now()
			if !due.After(now) {
				return refused("the deadline %s has passed", due.Format(time.RFC3339))
			}
			var id int64
			err = db.Write.QueryRowContext(ctx, `INSERT INTO todos (text, due_at_unix_ms, time_zone, created_at_unix_ms)
				VALUES (?, ?, ?, ?) RETURNING id`, in.Text, due.UnixMilli(), in.TimeZone, now.UnixMilli()).Scan(&id)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("todo %d saved, due %s", id, due.Format(time.RFC3339)), nil
		},
	}
}

func TodoList(db *store.DB) Tool {
	return Tool{
		Name:        "todo_list",
		Description: "Lists the open todos as a JSON array with their ids, text and deadline, earliest deadline first.",
		Schema:      json.RawMessage(`{"type":"object","properties":{}}`),
		Effect:      ReadOnly,
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			rows, err := db.Read.QueryContext(ctx, `SELECT id, text, due_at_unix_ms, time_zone
				FROM todos WHERE done_at_unix_ms IS NULL ORDER BY due_at_unix_ms, id`)
			if err != nil {
				return "", err
			}
			defer rows.Close()
			type listed struct {
				ID   int64  `json:"id"`
				Text string `json:"text"`
				Due  string `json:"due"`
			}
			list := []listed{}
			for rows.Next() {
				var t listed
				var dueMs int64
				var zoneName string
				if err := rows.Scan(&t.ID, &t.Text, &dueMs, &zoneName); err != nil {
					return "", err
				}
				zone, err := time.LoadLocation(zoneName)
				if err != nil {
					return "", err
				}
				t.Due = time.UnixMilli(dueMs).In(zone).Format(time.RFC3339)
				list = append(list, t)
			}
			if err := rows.Err(); err != nil {
				return "", err
			}
			out, err := json.Marshal(list)
			return string(out), err
		},
	}
}

func TodoDone(db *store.DB) Tool {
	return Tool{
		Name:        "todo_done",
		Description: "Marks an open todo as done by id. A done todo sends no reminder.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`),
		Effect:      SideEffecting,
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct{ ID int64 }
			if err := json.Unmarshal(args, &in); err != nil {
				return refused("the arguments do not match the schema")
			}
			res, err := db.Write.ExecContext(ctx, `UPDATE todos SET done_at_unix_ms = ? WHERE id = ? AND done_at_unix_ms IS NULL`,
				time.Now().UnixMilli(), in.ID)
			if err != nil {
				return "", err
			}
			if n, err := res.RowsAffected(); err != nil {
				return "", err
			} else if n == 0 {
				return refused("no open todo %d", in.ID)
			}
			return fmt.Sprintf("todo %d done", in.ID), nil
		},
	}
}

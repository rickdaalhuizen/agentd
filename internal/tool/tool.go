package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rickdaalhuizen/agentd/internal/fetch"
)

// Effect is required: the zero value is invalid, so a tool never gets a class by omission.
type Effect int

const (
	ReadOnly Effect = iota + 1
	SideEffecting
)

// A SideEffecting tool changes something outside agentd and runs only after the owner approves its exact arguments.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
	Effect      Effect
	Run         func(ctx context.Context, args json.RawMessage) (string, error)
}

var ClockNow = Tool{
	Name:        "clock_now",
	Description: "Returns the current date and time in UTC as an RFC 3339 timestamp.",
	Schema:      json.RawMessage(`{"type":"object","properties":{}}`),
	Effect:      ReadOnly,
	Run: func(context.Context, json.RawMessage) (string, error) {
		return time.Now().UTC().Format(time.RFC3339), nil
	},
}

type runIDKey struct{}

func WithRunID(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, runIDKey{}, id)
}

func runID(ctx context.Context) int64 {
	id, _ := ctx.Value(runIDKey{}).(int64)
	return id
}

func refused(format string, a ...any) (string, error) {
	return "refused: " + fmt.Sprintf(format, a...), nil
}

func responseText(resp fetch.Response) string {
	contentType := resp.Header.Get("Content-Type")
	if text := fetch.Text(contentType, resp.Body); text != "" {
		return text
	}
	return "(no text: unsupported content type " + contentType + ")"
}

// asData marks outside text for the model. A closing tag inside the text cannot end the block early.
func asData(resp fetch.Response, text string) string {
	text = strings.ReplaceAll(text, "</external_data", `<\/external_data`)
	return fmt.Sprintf("<external_data source=%q status=\"%d\">\n%s\n</external_data>", resp.URL, resp.Status, text)
}

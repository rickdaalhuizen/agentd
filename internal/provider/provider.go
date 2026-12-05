package provider

import "encoding/json"

type ToolUse struct {
	ID    string
	Name  string
	Input json.RawMessage
}

type ToolResult struct {
	ToolUseID string
	Content   string
	IsError   bool
}

type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// An assistant message may carry ToolUses after its text. A user message with ToolResults carries no text.
type Message struct {
	Role        string
	Content     string
	ToolUses    []ToolUse
	ToolResults []ToolResult
}

type Request struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []Tool
	MaxTokens int
}

// A Result returned next to an error holds what the provider reported before the failure.
type Result struct {
	Usage      Usage
	StopReason string
	ToolUses   []ToolUse
}

type Usage struct {
	InputTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	OutputTokens     int64
}

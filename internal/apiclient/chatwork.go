package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// What a chat's live turn is executing (task 175, §5.5, §13.2).

// EventChatWork is the durable event a turn publishes when it starts or ends
// waiting on background work after its agent answered. ChatWorkChunk is the
// live-output chunk every change of the list publishes on the chat's stream;
// neither carries the list, which ChatWork reads.
const (
	EventChatWork = "chat.work_changed"
	ChatWorkChunk = "chat.work"
)

// The kinds of a ChatWorkItem.
const (
	WorkSubagent = "subagent"
	WorkCommand  = "command"
)

// WorkRunning is the State of a ChatCall that has not ended.
const WorkRunning = "running"

// ChatWork is what a chat's live turn is executing.
type ChatWork struct {
	TurnID int64 `json:"turn_id"`
	// Waiting is a turn whose agent has answered, held open for Items.
	Waiting bool           `json:"waiting"`
	Items   []ChatWorkItem `json:"items"`
}

// ChatWorkItem is one running subagent or shell command.
type ChatWorkItem struct {
	CallID       string `json:"call_id"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	SubagentType string `json:"subagent_type"`
	// Background is work the agent is not waiting on.
	Background  bool      `json:"background"`
	StartedAt   time.Time `json:"started_at"`
	LastTool    string    `json:"last_tool"`
	ToolUses    int       `json:"tool_uses"`
	TotalTokens int64     `json:"total_tokens"`
	CanStop     bool      `json:"can_stop"`
}

// ChatCall is one tool call of a turn whole: a subagent with its prompt, its
// records and its report, or a command with its output.
type ChatCall struct {
	CallID     string `json:"call_id"`
	TurnSeq    int    `json:"turn_seq"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Title      string `json:"title"`
	Background bool   `json:"background"`
	// State is `running`, or how the call ended.
	State            string             `json:"state"`
	Summary          string             `json:"summary"`
	StartedAt        *time.Time         `json:"started_at"`
	DurationMS       int64              `json:"duration_ms"`
	ExitCode         *int               `json:"exit_code"`
	Command          string             `json:"command"`
	Output           string             `json:"output"`
	OutputTruncated  bool               `json:"output_truncated"`
	Prompt           string             `json:"prompt"`
	SubagentType     string             `json:"subagent_type"`
	Report           string             `json:"report"`
	LastTool         string             `json:"last_tool"`
	ToolUses         int                `json:"tool_uses"`
	TotalTokens      int64              `json:"total_tokens"`
	Records          []TranscriptRecord `json:"-"`
	RecordsTruncated bool               `json:"records_truncated"`
	CanStop          bool               `json:"can_stop"`
}

// ChatWork is GET /v1/chats/{id}/work.
func (c *Client) ChatWork(ctx context.Context, chatID int64) (*ChatWork, error) {
	var out ChatWork
	if err := c.get(ctx, fmt.Sprintf("/v1/chats/%d/work", chatID), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StopChatWork is POST /v1/chats/{id}/work/stop: it ends one background item
// and leaves the turn running. Work no longer running, and an agent that
// cannot stop one item, are a 409 invalid_state.
func (c *Client) StopChatWork(ctx context.Context, chatID int64, callID string) error {
	return c.post(ctx, fmt.Sprintf("/v1/chats/%d/work/stop", chatID), map[string]string{"call_id": callID}, nil)
}

// ChatCall is GET /v1/chats/{id}/turns/{seq}/call.
func (c *Client) ChatCall(ctx context.Context, chatID int64, seq int, callID string) (*ChatCall, error) {
	var out struct {
		ChatCall
		Raw []json.RawMessage `json:"records"`
	}
	path := fmt.Sprintf("/v1/chats/%d/turns/%d/call?call_id=%s", chatID, seq, url.QueryEscape(callID))
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	for _, raw := range out.Raw {
		if rec, ok := decodeRecord(raw); ok {
			out.Records = append(out.Records, rec)
		}
	}
	return &out.ChatCall, nil
}

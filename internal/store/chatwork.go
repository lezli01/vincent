package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// EventChatWork is a chat's live turn starting or ending a wait on background
// work after its agent answered (task 175, §13.3). Nothing is stored for it —
// what a turn is executing lives with the process — so the event is the whole
// record: chatEvent's payload plus the turn and `waiting`.
const EventChatWork = "chat.work_changed"

// RecordChatWork appends chat.work_changed and publishes it post-commit.
func (s *Store) RecordChatWork(ctx context.Context, chatID, turnID int64, waiting bool) error {
	c, err := s.GetChat(ctx, chatID)
	if err != nil {
		return err
	}
	ev, err := chatEvent(EventChatWork, c, nil)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := json.Unmarshal(ev.Payload, &body); err != nil {
		return fmt.Errorf("marshal %s event: %w", EventChatWork, err)
	}
	body["turn_id"], body["waiting"] = turnID, waiting
	if ev.Payload, err = json.Marshal(body); err != nil {
		return fmt.Errorf("marshal %s event: %w", EventChatWork, err)
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error { return appendEventTx(ctx, tx, ev) }); err != nil {
		return err
	}
	s.notify(ev)
	return nil
}

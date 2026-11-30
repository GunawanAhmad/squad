package storetest

import (
	"context"
	"testing"
	"time"

	"squad/store"
	"squad/tools"
)

// Fixtures for tool tests (tools/ and daily/): a fixed clock, and a tool call
// seeded the way a real turn makes one.
var (
	Now      = time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC) // 09:00 Asia/Makassar
	Day      = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) // the logical day at Now
	Makassar = func() *time.Location {
		loc, err := time.LoadLocation("Asia/Makassar")
		if err != nil {
			panic(err)
		}
		return loc
	}()
)

// ToolEnv seeds a conversation, run and tool call, because records reference
// the write that created them, and returns the Env a tool runs with.
func ToolEnv(t testing.TB, db *store.Store, allowed ...string) (tools.Env, int64) {
	t.Helper()
	ctx := context.Background()
	conv := "daily:2026-12-01"
	if _, err := db.CreateConversation(ctx, store.Conversation{ID: conv, CharacterID: "assistant"}); err != nil {
		t.Fatal(err)
	}
	runID, err := db.StartRun(ctx, store.Run{Kind: "turn", ConversationID: &conv, Model: "fake", Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	call, err := db.StartToolCall(ctx, store.ToolCall{RunID: runID, Name: "test", Args: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := db.AddMessage(ctx, store.Message{ConversationID: conv, Role: "user", Content: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	return tools.Env{
		CharacterID: "assistant", ConversationID: conv, Allowed: allowed,
		Now: Now, DB: db, Loc: Makassar, Day: Day, DayStartsAt: 4 * time.Hour,
		ToolCallID: call.ID, SourceMessageID: &msg.ID,
	}, call.ID
}

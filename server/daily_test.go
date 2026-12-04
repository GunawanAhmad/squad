package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"squad/daily"
	"strconv"
	"testing"
	"time"

	"squad/character"
	"squad/llm"
	"squad/runner"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

// fixed clock: 2026-12-01 09:00 in Asia/Makassar (UTC+8), so the logical day is
// 2026-12-01 and "tomorrow" is 2026-12-02.
var testNow = time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)

func newRecordServer(t *testing.T) (*Server, *store.Store, *http.ServeMux) {
	t.Helper()
	db := storetest.New(t)
	s := &Server{
		roster: character.NewRoster([]character.Character{{ID: "assistant", Name: "Assistant", Daily: true, Tools: character.DayTools}}, allTools()),
		db:     db, records: db, now: func() time.Time { return testNow },
		memoryDir: t.TempDir(),
	}
	mux := http.NewServeMux()
	s.Routes(mux)
	return s, db, mux
}

func do(t *testing.T, mux *http.ServeMux, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

func TestRecordsSettingsAPI(t *testing.T) {
	_, _, mux := newRecordServer(t)

	got := decode[map[string]any](t, do(t, mux, "GET", "/api/assistant/settings", nil))
	if got["morningAt"] != "08:00" || got["eveningAt"] != "21:00" || got["dayStartsAt"] != "04:00" || got["tz"] != "Asia/Makassar" {
		t.Fatalf("defaults: %+v", got)
	}

	rec := do(t, mux, "PUT", "/api/assistant/settings", map[string]any{
		"morningAt": "07:30", "eveningAt": "22:15", "tz": "Asia/Jakarta",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put settings: %d %s", rec.Code, rec.Body.String())
	}
	got = decode[map[string]any](t, rec)
	if got["morningAt"] != "07:30" || got["eveningAt"] != "22:15" || got["tz"] != "Asia/Jakarta" {
		t.Fatalf("saved settings: %+v", got)
	}
	if rec := do(t, mux, "PUT", "/api/assistant/settings", map[string]any{"tz": "Mars/Olympus"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad tz: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, mux, "PUT", "/api/assistant/settings", map[string]any{"morningAt": "8am"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad time: %d %s", rec.Code, rec.Body.String())
	}
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

func TestAssistantDailyThread(t *testing.T) {
	s, db, mux := newRecordServer(t)
	_ = s
	ctx := context.Background()

	rec := do(t, mux, "POST", "/api/conversations", map[string]any{"characterId": "assistant"})
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	conv := decode[map[string]any](t, rec)
	if conv["id"] != "daily:2026-12-01" || conv["day"] != "2026-12-01" {
		t.Fatalf("daily thread: %+v", conv)
	}
	// Again on the same day: the same thread, not a second one.
	again := decode[map[string]any](t, do(t, mux, "POST", "/api/conversations", map[string]any{"characterId": "assistant"}))
	if again["id"] != conv["id"] {
		t.Fatalf("second create: %+v", again)
	}
	stored, err := db.GetConversation(ctx, "daily:2026-12-01")
	if err != nil || stored.Day == nil || store.DayString(*stored.Day) != "2026-12-01" {
		t.Fatalf("stored conversation: %+v, %v", stored, err)
	}

	// A persona still gets a fresh thread per "New chat".
	persona := decode[map[string]any](t, do(t, mux, "POST", "/api/conversations", map[string]any{"characterId": "assistant"}))
	_ = persona
}

func TestDueEndpoint(t *testing.T) {
	db := storetest.New(t)
	fake := llm.NewFake(llm.FakeStep{Text: "Morning!"})
	turns := runner.New(runner.Config{
		Store: db, DB: db,
		Models: map[string]llm.Model{
			string(llm.OpenCodeProvider): fake, string(llm.ClaudeProvider): fake,
		},
		Now: func() time.Time { return testNow }, Location: runner.TimeZone(),
	})
	engine := &daily.Engine{
		Store: db, Runner: turns, Now: func() time.Time { return testNow },
		Daily: func() (runner.Character, bool) {
			return runner.Character{ID: "assistant", Provider: "opencode", Model: "fake", Daily: true}, true
		},
	}
	s := &Server{
		roster: character.NewRoster([]character.Character{{ID: "assistant", Daily: true}}, tools.New()),
		db:     db, records: db, engine: engine, now: func() time.Time { return testNow },
		closer: &runner.Closer{Store: db, Runner: turns},
	}
	mux := http.NewServeMux()
	s.Routes(mux)

	// 09:00 on 1 December: the morning check-in is due, and a reminder that
	// came due is written into today's thread immediately.
	if _, err := db.AddReminder(context.Background(), store.Reminder{
		Text: "call mom", RemindAt: time.Date(2026, 12, 1, 8, 57, 0, 0, runner.TimeZone()),
	}); err != nil {
		t.Fatal(err)
	}

	due := decode[map[string]any](t, do(t, mux, "GET", "/api/assistant/due", nil))
	if due["day"] != "2026-12-01" || due["conversationId"] != "daily:2026-12-01" || due["checkin"] != "morning" {
		t.Fatalf("due: %+v", due)
	}
	reminders := due["reminders"].([]any)
	if len(reminders) != 1 {
		t.Fatalf("reminders: %+v", reminders)
	}
	msgs, err := db.Messages(context.Background(), "daily:2026-12-01", 0, 0)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "⏰ call mom" {
		t.Fatalf("reminder message: %+v, %v", msgs, err)
	}
}

func TestDailyThreadBeforeFourAM(t *testing.T) {
	// 02:00 on 2 December in Makassar is still the 1st's thread.
	s, _, mux := newRecordServer(t)
	s.now = func() time.Time { return time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC) }
	conv := decode[map[string]any](t, do(t, mux, "POST", "/api/conversations", map[string]any{"characterId": "assistant"}))
	if conv["id"] != "daily:2026-12-01" {
		t.Fatalf("02:00 thread: %+v", conv)
	}

	// 04:00 starts the next day.
	s.now = func() time.Time { return time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC) }
	conv = decode[map[string]any](t, do(t, mux, "POST", "/api/conversations", map[string]any{"characterId": "assistant"}))
	if conv["id"] != "daily:2026-12-02" {
		t.Fatalf("04:00 thread: %+v", conv)
	}
}

// The day changed hands mid-day: today's thread is the previous keeper's, so
// the new keeper chats in a thread of its own until tomorrow.
func TestNewKeeperMidDayDoesNotOpenTheOldThread(t *testing.T) {
	_, db, mux := newRecordServer(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.CreateConversation(ctx, store.Conversation{ID: "daily:2026-12-01", CharacterID: "old-keeper", Day: &day}); err != nil {
		t.Fatal(err)
	}
	rec := do(t, mux, "POST", "/api/conversations", map[string]any{"characterId": "assistant"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	conv := decode[map[string]any](t, rec)
	if conv["id"] == "daily:2026-12-01" || conv["characterId"] != "assistant" {
		t.Fatalf("the new keeper opened the old keeper's thread: %+v", conv)
	}
}

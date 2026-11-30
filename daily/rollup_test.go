package daily

import (
	"context"
	"strings"
	"testing"
	"time"

	"squad/llm"
	"squad/runner"
	"squad/store"
)

// A slow rolling summary must never delay a check-in.
func TestSummaryDoesNotBlockCheckin(t *testing.T) {
	now := local(9, 0)
	e, _, _ := newTestEngine(t, now, llm.FakeStep{Text: "Morning!"})
	e.summary.Lock() // a summary is running
	defer e.summary.Unlock()

	plan := Plan{Day: runner.LogicalDay(now, testLoc, 4*time.Hour), ConversationID: "daily:2026-12-01", Checkin: CheckinMorning}
	if res := e.Execute(context.Background(), plan); res.Status != "sent" {
		t.Fatalf("check-in waited for a close job: %+v", res)
	}
}

func TestSummaryRollsUpOlderMessages(t *testing.T) {
	now := local(9, 0)
	e, st, fake := newTestEngine(t, now,
		llm.FakeStep{Text: "Earlier: we discussed the API refactor and the report."},
		llm.FakeStep{Text: "reply"},
	)
	e.Window = 10
	ctx := context.Background()
	day := runner.LogicalDay(now, testLoc, 4*time.Hour)
	conv := "daily:" + store.DayString(day)
	if _, err := st.CreateConversation(ctx, store.Conversation{ID: conv, CharacterID: "assistant", Day: &day}); err != nil {
		t.Fatal(err)
	}
	var lastID int64
	var ids []int64
	for i := 1; i <= 40; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		m, err := st.AddMessage(ctx, store.Message{ConversationID: conv, Role: role, Content: strings.Repeat("x", 5) + " message " + store.DayString(day)})
		if err != nil {
			t.Fatal(err)
		}
		lastID = m.ID
		ids = append(ids, m.ID)
	}
	// A message forgotten before the run must not make the summary abort
	// forever; it is already excluded from the prompt by the fresh loop.
	if err := st.ForgetMessage(ctx, "assistant", ids[5]); err != nil {
		t.Fatal(err)
	}

	if !e.summaryNeeded(ctx, day, e.settings(ctx)) {
		t.Fatal("summary not needed after 40 messages with a 10-message window")
	}
	e.maybeSummarize(ctx, e.settings(ctx))

	updated, err := st.GetConversation(ctx, conv)
	if err != nil || updated.Summary == "" || updated.SummaryUpto == nil {
		t.Fatalf("summary not stored: %+v, %v", updated, err)
	}
	if *updated.SummaryUpto >= lastID {
		t.Fatalf("summary covers the live window: upto %d of %d", *updated.SummaryUpto, lastID)
	}
	if !strings.Contains(updated.Summary, "API refactor") {
		t.Fatalf("summary: %q", updated.Summary)
	}

	// The next turn sees the summary and not the summarized messages.
	r := e.Runner
	char, _ := e.Daily()
	if _, err := r.Turn(ctx, runner.TurnRequest{
		ConversationID: conv, Character: char, Input: "what next?",
	}, nil); err != nil {
		t.Fatal(err)
	}
	reqs := fake.Requests()
	system := reqs[len(reqs)-1].System
	if !strings.Contains(system, "<summary>") || !strings.Contains(system, "API refactor") {
		t.Fatalf("summary missing from context:\n%s", system)
	}
}

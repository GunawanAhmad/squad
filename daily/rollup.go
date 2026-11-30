package daily

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"squad/llm"
	"squad/runner"
	"squad/store"
)

// The rolling summary keeps today's thread inside the context window: once
// the thread outgrows it, the older part is compressed on the jobs model.

const maxSummaryLen = 1200

// ExecuteSummary runs the rolling summary in the background when Decide found
// today's thread too long. It is cheap when nothing is due.
func (e *Engine) ExecuteSummary(ctx context.Context, plan Plan) {
	if !plan.Summary || e.Store == nil || e.Runner == nil || !e.summary.TryLock() {
		return
	}
	defer e.summary.Unlock()
	e.maybeSummarize(ctx, e.settings(ctx))
}

func (e *Engine) jobsModel(ctx context.Context) (llm.Model, string, error) {
	if e.Runner == nil {
		return nil, "", fmt.Errorf("no runner")
	}
	return e.Runner.JobsModel(e.settings(ctx))
}

// summaryNeeded is the cheap check Decide runs; maybeSummarize does the work.
func (e *Engine) summaryNeeded(ctx context.Context, day time.Time, set runner.Settings) bool {
	conv, err := e.Store.GetConversation(ctx, DailyConversationID(day))
	if err != nil {
		return false
	}
	msgs, err := e.Store.Messages(ctx, conv.ID, 0, 0)
	if err != nil {
		return false
	}
	fresh := 0
	for _, m := range msgs {
		if m.Role != "user" && m.Role != "assistant" || m.ForgottenAt != nil {
			continue
		}
		if conv.SummaryUpto != nil && m.ID <= *conv.SummaryUpto {
			continue
		}
		fresh++
	}
	window := e.Window
	if window <= 0 {
		window = runner.DefaultWindow
	}
	return fresh > window+8
}

// ---- rolling summary ------------------------------------------------------

// maybeSummarize compresses the part of today's thread that fell out of the
// window. It runs on jobs_model and only stores a summary it validated.
func (e *Engine) maybeSummarize(ctx context.Context, set runner.Settings) {
	model, modelID, err := e.jobsModel(ctx)
	if err != nil {
		log.Printf("summary: %v", err)
		return
	}
	now := e.now()
	convID := DailyConversationID(runner.LogicalDay(now, set.Loc, set.DayStartsAt))
	conv, err := e.Store.GetConversation(ctx, convID)
	if err != nil {
		return // no thread yet
	}
	msgs, err := e.Store.Messages(ctx, convID, 0, 0)
	if err != nil {
		log.Printf("summary: reading: %v", err)
		return
	}
	var fresh []store.Message
	wasForgotten := map[int64]bool{}
	for _, m := range msgs {
		if m.ForgottenAt != nil {
			wasForgotten[m.ID] = true
			continue
		}
		if (m.Role == "user" || m.Role == "assistant") &&
			(conv.SummaryUpto == nil || m.ID > *conv.SummaryUpto) {
			fresh = append(fresh, m)
		}
	}
	window := e.Window
	if window <= 0 {
		window = runner.DefaultWindow
	}
	if len(fresh) <= window+8 {
		return
	}
	older := fresh[:len(fresh)-window]
	if len(older) < 8 {
		return
	}

	var b strings.Builder
	b.WriteString("Summarize this part of today's conversation for later context. Keep names, decisions, numbers and dates. ")
	b.WriteString("Do not add advice or anything that was not said. runner.At most 800 characters, plain text.\n\n")
	if conv.Summary != "" {
		b.WriteString("Existing summary:\n" + conv.Summary + "\n\n")
	}
	used := 0
	var lastID int64
	for _, m := range older {
		line := fmt.Sprintf("%s: %s\n", m.Role, runner.Clip(m.Content, 600))
		if used+len(line) > 12000 {
			break
		}
		b.WriteString(line)
		used += len(line)
		lastID = m.ID
	}
	if lastID == 0 {
		return
	}

	runID, err := e.Store.StartRun(ctx, store.Run{
		Kind: "summary", ConversationID: &convID, Model: modelID,
		Context: []byte(`{"section":"summary"}`), Status: runner.StatusRunning,
	})
	if err != nil {
		log.Printf("summary: starting run: %v", err)
		return
	}
	resp, err := model.Stream(ctx, llm.Request{
		Model: modelID, Session: "summary",
		System:   "You compress conversations faithfully. You never add advice or invent details.",
		Messages: []llm.Message{{Role: "user", Content: b.String()}},
	}, func(string) {})
	var in, out *int
	if resp.Usage.InputTokens > 0 || resp.Usage.OutputTokens > 0 {
		i, o := resp.Usage.InputTokens, resp.Usage.OutputTokens
		in, out = &i, &o
	}
	if err != nil {
		_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusError, err.Error(), in, out)
		log.Printf("summary: %v", err)
		return
	}
	summary := strings.TrimSpace(resp.Text)
	if summary == "" || len(summary) > maxSummaryLen {
		msg := fmt.Sprintf("summary rejected: %d characters", len(summary))
		_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusError, msg, in, out)
		return
	}
	// A message may have been forgotten while the model was running. Never
	// store a summary that quotes something the user just deleted.
	nowMsgs, err := e.Store.Messages(ctx, convID, 0, 0)
	if err != nil {
		_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusError, err.Error(), in, out)
		return
	}
	for _, m := range nowMsgs {
		if !wasForgotten[m.ID] && m.ID <= lastID && m.ForgottenAt != nil {
			_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusError, "messages forgotten during summary", in, out)
			return
		}
	}
	// If a forget cleared the summary the prompt was built from, never write a
	// replacement that still quotes the old text.
	if latest, err := e.Store.GetConversation(ctx, convID); err != nil || latest.Summary != conv.Summary {
		_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusError, "summary changed during the run", in, out)
		return
	}
	if err := e.Store.SetSummary(ctx, convID, summary, lastID); err != nil {
		_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusError, err.Error(), in, out)
		return
	}
	_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, runner.StatusOK, "", in, out)
}

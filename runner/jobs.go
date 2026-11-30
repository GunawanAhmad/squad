package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"squad/llm"
	"squad/store"
)

// The day close extracts durable facts from every character's finished days.
// It runs on jobs_model, one job at a time, never in a check-in's path, and its
// output is validated in Go before anything is applied. It needs no daily
// agent: every character with memory keeps learning.

const (
	maxCloseMessages = 60
	maxCloseFacts    = 80
	closeLookback    = 7 // days back to look for unclosed days
	closePerPass     = 3 // do not burst after time away
	maxAttempts      = 3 // a close that keeps failing stops retrying
)

// Closer runs the day close.
type Closer struct {
	Store   *store.Store
	Runner  *Runner
	Setting func(ctx context.Context) Settings
	// MemoryEnabled reports whether a character has its memory stack. A
	// character with context "none" is not closed: the day-close job must not
	// learn facts for an agent whose memory is off. Nil means every character
	// with messages is closed.
	MemoryEnabled func(characterID string) bool
	// Before runs at the start of every poll; main.go puts the lazy daily
	// backup here, so it happens whether or not a daily agent is installed.
	Before func(ctx context.Context, now time.Time)

	jobs jobState
}

// ClosePlan is what Decide claimed: the (day, character) pairs to close.
type ClosePlan struct {
	Day   time.Time
	Close []CloseJob
}

func (e *Closer) settings(ctx context.Context) Settings {
	if e.Setting != nil {
		return e.Setting(ctx)
	}
	return DefaultSettings()
}

// Decide claims the past days that still need closing. It never calls a model.
func (e *Closer) Decide(ctx context.Context, now time.Time) (ClosePlan, error) {
	if e.Store == nil {
		return ClosePlan{}, errors.New("day close: no store")
	}
	if e.Before != nil {
		e.Before(ctx, now)
	}
	set := e.settings(ctx)
	day := LogicalDay(now, set.Loc, set.DayStartsAt)
	jobs, err := e.closeJobs(ctx, day, set)
	return ClosePlan{Day: day, Close: jobs}, err
}

// jobState is separate from the check-in lock: a slow close job must never
// delay a morning check-in.
type jobState struct {
	mu   sync.Mutex
	busy bool
}

func (j *jobState) acquire() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.busy {
		return false
	}
	j.busy = true
	return true
}

func (j *jobState) release() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.busy = false
}

// CloseJob is one (day, character) pair whose facts still need extracting. The
// day-close job runs per owner, so one character's failure never re-applies or
// blocks another's.
type CloseJob struct {
	Day         time.Time
	CharacterID string
}

// closeJobs claims the past (day, character) pairs that still need closing.
// Claiming is a checkins row keyed by (day, kind, character_id), so two polls
// cannot close the same pair twice and a failed character retries alone.
func (e *Closer) closeJobs(ctx context.Context, today time.Time, set Settings) ([]CloseJob, error) {
	var jobs []CloseJob
	for i := 1; i <= closeLookback && len(jobs) < closePerPass; i++ {
		day := today.AddDate(0, 0, -i)
		from := At(day, set.DayStartsAt, set.Loc)
		to := At(day.AddDate(0, 0, 1), set.DayStartsAt, set.Loc)
		chars, err := e.Store.DayCharacters(ctx, day, from, to)
		if err != nil {
			return jobs, err
		}
		for _, characterID := range chars {
			if len(jobs) >= closePerPass {
				break
			}
			// "context: none" means nothing, including extraction: an agent
			// whose memory is off must not have its day mined into facts.
			if e.MemoryEnabled != nil && !e.MemoryEnabled(characterID) {
				continue
			}
			c, err := e.Store.Checkin(ctx, day, "close", characterID)
			switch {
			case err == nil:
				retryable := c.Status == "pending" || (c.Status == "failed" && c.Attempts < maxAttempts)
				if retryable {
					jobs = append(jobs, CloseJob{Day: day, CharacterID: characterID})
				}
				continue
			case err != nil && !errors.Is(err, store.ErrNotFound):
				return jobs, err
			}
			claimed, err := e.Store.ClaimCheckin(ctx, day, "close", characterID)
			if err != nil {
				return jobs, err
			}
			if claimed {
				jobs = append(jobs, CloseJob{Day: day, CharacterID: characterID})
			}
		}
	}
	return jobs, nil
}

// ExecuteJobs runs the claimed close jobs, one at a time. The poll calls it in
// the background; it is cheap when nothing is due.
func (e *Closer) ExecuteJobs(ctx context.Context, plan ClosePlan) {
	if e.Store == nil || e.Runner == nil || len(plan.Close) == 0 {
		return
	}
	if !e.jobs.acquire() {
		return
	}
	defer e.jobs.release()

	set := e.settings(ctx)
	for _, job := range plan.Close {
		e.closeDay(ctx, job, set)
	}
}

// closeDay extracts durable facts from one character's finished day and applies
// them to that character only.
func (e *Closer) closeDay(ctx context.Context, job CloseJob, set Settings) {
	day, characterID := job.Day, job.CharacterID
	// A plan may have been made while another poll was already running this
	// pair. Re-read the row now that the jobs lock is held; a finished or
	// exhausted pair must not be extracted twice.
	if c, err := e.Store.Checkin(ctx, day, "close", characterID); err == nil {
		if c.Status == "sent" || c.Status == "skipped" {
			return
		}
		if c.Status == "failed" && c.Attempts >= maxAttempts {
			return
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		log.Printf("close %s/%s: checking status: %v", store.DayString(day), characterID, err)
		return
	}
	model, modelID, err := e.jobsModel(ctx)
	if err != nil {
		log.Printf("close %s/%s: %v", store.DayString(day), characterID, err)
		e.failClose(ctx, job)
		return
	}
	dayStart := At(day, set.DayStartsAt, set.Loc)
	nextStart := At(day.AddDate(0, 0, 1), set.DayStartsAt, set.Loc)

	msgs, err := e.Store.DayMessages(ctx, characterID, day, dayStart, nextStart)
	if err != nil {
		log.Printf("close %s/%s: reading messages: %v", store.DayString(day), characterID, err)
		e.failClose(ctx, job)
		return
	}
	if len(msgs) == 0 {
		// Nothing was said; the pair is closed with nothing extracted.
		if err := e.Store.FinishCheckin(ctx, day, "close", characterID, "sent", nil, nil); err != nil {
			log.Printf("close %s/%s: marking empty day: %v", store.DayString(day), characterID, err)
		}
		return
	}
	facts, err := e.Store.Facts(ctx, characterID, store.FactFilter{Status: []string{"active"}, Limit: maxCloseFacts})
	if err != nil {
		log.Printf("close %s/%s: reading facts: %v", store.DayString(day), characterID, err)
		e.failClose(ctx, job)
		return
	}

	prompt, truncated := closePrompt(characterID, day, set, msgs, facts)
	runCtx, _ := json.Marshal(map[string]any{"day": store.DayString(day), "character_id": characterID, "messages": len(msgs), "facts": len(facts), "truncated": truncated})
	runID, err := e.Store.StartRun(ctx, store.Run{Kind: "close", Model: modelID, Context: runCtx, Status: StatusRunning})
	if err != nil {
		log.Printf("close %s/%s: starting run: %v", store.DayString(day), characterID, err)
		e.failClose(ctx, job)
		return
	}
	finish := func(status, errMsg string, usage llm.Usage) {
		var in, out *int
		if usage.InputTokens > 0 || usage.OutputTokens > 0 {
			i, o := usage.InputTokens, usage.OutputTokens
			in, out = &i, &o
		}
		_ = e.Store.FinishRun(context.WithoutCancel(ctx), runID, status, errMsg, in, out)
	}

	raw, usage, err := CallStructured(ctx, StructuredSpec{
		Model: model, ModelID: modelID, Session: "day-close",
		System: "You extract durable facts about the user from one agent's conversations with them. You never give advice and never invent anything.",
		Prompt: prompt,
		Schema: `{"facts":[{"op":"ADD|SUPERSEDE|NONE","id":0,"text":"...","category":"preference|person|circumstance|goal|work|health|general","core":false,"about":"me|<character id>","source_message_id":0}]}`,
	})
	if err != nil {
		log.Printf("close %s/%s: %v", store.DayString(day), characterID, err)
		finish(StatusError, err.Error(), usage)
		e.failClose(ctx, job)
		return
	}

	ops, rejects := validateCloseDoc(raw, characterID, facts, msgs)
	if len(rejects) > 0 {
		e.recordRejects(ctx, runID, map[string]any{
			"day": store.DayString(day), "character_id": characterID, "rejected": rejects, "applied": len(ops),
		})
	}
	applied, err := e.Store.ApplyFactOps(ctx, characterID, day, ops)
	if err != nil {
		log.Printf("close %s/%s: applying facts: %v", store.DayString(day), characterID, err)
		finish(StatusError, err.Error(), usage)
		e.failClose(ctx, job)
		return
	}
	// Keep the final trace: how many items were applied and refused.
	e.recordRejects(ctx, runID, map[string]any{
		"day": store.DayString(day), "character_id": characterID, "rejected": rejects, "applied": applied,
	})
	finish(StatusOK, "", usage)
	if err := e.Store.FinishCheckin(ctx, day, "close", characterID, "sent", nil, &runID); err != nil {
		log.Printf("close %s/%s: marking sent: %v", store.DayString(day), characterID, err)
	}
}

func (e *Closer) failClose(ctx context.Context, job CloseJob) {
	if attempts, err := e.Store.FailCheckin(context.WithoutCancel(ctx), job.Day, "close", job.CharacterID); err != nil {
		log.Printf("close %s/%s: recording failure: %v", store.DayString(job.Day), job.CharacterID, err)
	} else if attempts >= maxAttempts {
		log.Printf("close %s/%s: giving up after %d attempts", store.DayString(job.Day), job.CharacterID, attempts)
	}
}

func (e *Closer) recordRejects(ctx context.Context, runID int64, doc map[string]any) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return
	}
	if err := e.Store.SetRunContext(context.WithoutCancel(ctx), runID, raw); err != nil {
		log.Printf("close: recording run context: %v", err)
	}
}

const closeSystemRules = `Rules:
- Only durable facts about the user: preferences, people, circumstances, goals, work, health.
- Not tasks, not what happened that day ("went to the gym"), not the assistant's words.
- If a new fact contradicts an existing one, SUPERSEDE that fact's id. Otherwise ADD.
- If nothing durable was said, return {"facts":[]}. Never invent or generalize.
- text: one short sentence, at most 300 characters.
- about: "me" when the fact is about the user. When another character in a room says something about the user or themselves, use that character's id instead.
- source_message_id: the #id of the message this fact came from, copied from the message lines; omit it if unclear.`

func closePrompt(characterID string, day time.Time, set Settings, msgs []store.DayMessage, facts []store.Fact) (string, bool) {
	var b strings.Builder
	truncated := false
	fmt.Fprintf(&b, "Close the day %s (%s) for the agent %q. Everything below is only what this agent was told.\n\n", store.DayString(day), day.Format("Monday"), characterID)
	if len(facts) > 0 {
		b.WriteString("Existing active facts:\n")
		for _, f := range facts {
			fmt.Fprintf(&b, "- #%d (%s) %s%s\n", f.ID, f.Category, f.Text, f.ProvenanceNote())
		}
		b.WriteString("\n")
	}
	b.WriteString("Messages from that day:\n")
	used := 0
	for i, m := range msgs {
		if i == maxCloseMessages || used > 12000 {
			fmt.Fprintf(&b, "- (%d more messages)\n", len(msgs)-i)
			truncated = true
			break
		}
		who := m.Speaker
		switch {
		case m.Role == "assistant" && who == "":
			who = characterID // its own reply; the copy's owner
		case who == "" || who == store.UserSpeaker:
			who = "user"
		}
		line := fmt.Sprintf("- [#%d] [%s] %s: %s\n", m.ID, m.CreatedAt.In(set.Loc).Format("15:04"), who, Clip(m.Content, 700))
		b.WriteString(line)
		used += len(line)
	}
	b.WriteString("\n")
	b.WriteString(closeSystemRules)
	return b.String(), truncated
}

// validateCloseDoc checks every item; only clean items become store ops. The
// facts and messages passed in are already for one character, and the checks
// here repeat that: a forged cross-owner SUPERSEDE id or source message id is
// rejected and recorded, never applied.
func validateCloseDoc(raw json.RawMessage, characterID string, existing []store.Fact, msgs []store.DayMessage) ([]store.FactOp, []string) {
	var doc struct {
		Facts []struct {
			Op              string `json:"op"`
			ID              int64  `json:"id"`
			Text            string `json:"text"`
			Category        string `json:"category"`
			Core            bool   `json:"core"`
			About           string `json:"about"`
			ToldBy          string `json:"told_by"` // ignored: the server derives it
			SourceMessageID *int64 `json:"source_message_id"`
		} `json:"facts"`
	}
	var rejects []string
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, []string{"document: " + err.Error()}
	}
	validSource := map[int64]bool{}
	allowedAbout := map[string]bool{store.UserSpeaker: true}
	speakerOf := map[int64]string{}
	roomDay := false
	for _, m := range msgs {
		if m.CharacterID != characterID {
			continue
		}
		validSource[m.ID] = true
		if m.Speaker != "" {
			speakerOf[m.ID] = m.Speaker
			if m.Speaker != store.UserSpeaker {
				allowedAbout[m.Speaker] = true
				roomDay = true
			}
		}
	}
	byID := map[int64]store.Fact{}
	byText := map[string]bool{}
	for _, f := range existing {
		if f.CharacterID != characterID {
			continue
		}
		byID[f.ID] = f
		byText[strings.ToLower(strings.TrimSpace(f.Text))] = true
	}

	var ops []store.FactOp
	for i, item := range doc.Facts {
		op := strings.ToUpper(strings.TrimSpace(item.Op))
		text := strings.TrimSpace(item.Text)
		switch op {
		case "NONE":
			continue
		case "ADD", "SUPERSEDE":
		default:
			rejects = append(rejects, fmt.Sprintf("item %d: op %q", i, item.Op))
			continue
		}
		if text == "" || len(text) > 300 {
			rejects = append(rejects, fmt.Sprintf("item %d: text is empty or longer than 300 characters", i))
			continue
		}
		category := strings.ToLower(strings.TrimSpace(item.Category))
		if category == "" {
			category = "general"
		}
		if !store.ValidFactCategory(category) {
			rejects = append(rejects, fmt.Sprintf("item %d: category %q", i, item.Category))
			continue
		}
		if byText[strings.ToLower(text)] {
			rejects = append(rejects, fmt.Sprintf("item %d: duplicate of an active fact", i))
			continue
		}
		if op == "SUPERSEDE" {
			if _, ok := byID[item.ID]; !ok {
				rejects = append(rejects, fmt.Sprintf("item %d: supersede of unknown or inactive fact %d", i, item.ID))
				continue
			}
		}
		if item.SourceMessageID != nil && *item.SourceMessageID <= 0 {
			item.SourceMessageID = nil
		}
		if item.SourceMessageID != nil && !validSource[*item.SourceMessageID] {
			rejects = append(rejects, fmt.Sprintf("item %d: source_message_id %d is not from this day", i, *item.SourceMessageID))
			continue
		}
		// In a room the provenance matters: without a source message we cannot
		// tell the user's words from another character's, so the fact is
		// refused rather than recorded as "came from the user".
		if roomDay && item.SourceMessageID == nil {
			rejects = append(rejects, fmt.Sprintf("item %d: source_message_id is required on a room day", i))
			continue
		}
		about := strings.TrimSpace(item.About)
		if about == "" {
			about = store.UserSpeaker
		}
		if !allowedAbout[about] {
			rejects = append(rejects, fmt.Sprintf("item %d: about %q is not a speaker today", i, item.About))
			continue
		}
		// told_by is never taken from the model: it is who said the source
		// message ("" when the user said it).
		toldBy := ""
		if item.SourceMessageID != nil {
			toldBy = store.ToldBy(speakerOf[*item.SourceMessageID])
		}
		ops = append(ops, store.FactOp{Op: op, ID: item.ID, Text: text, Category: category, Core: item.Core,
			About: about, ToldBy: toldBy, SourceMessageID: item.SourceMessageID})
		byText[strings.ToLower(text)] = true
		if op == "SUPERSEDE" {
			delete(byID, item.ID) // a second supersede of the same row is invalid
		}
	}
	return ops, rejects
}

func (e *Closer) jobsModel(ctx context.Context) (llm.Model, string, error) {
	if e.Runner == nil {
		return nil, "", fmt.Errorf("no runner")
	}
	return e.Runner.JobsModel(e.settings(ctx))
}

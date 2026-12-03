package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm/acp"
	"squad/store"
)

// Choices the user can give an approval.
const (
	ChoiceAllow     = "allow"
	ChoiceAllowTask = "allow_task" // allow this exact command again for the rest of the task
	ChoiceReject    = "reject"
)

// permit answers the agent's permission request for a task:
//  1. an edit whose every location is inside the folder runs;
//  2. a command the user allowed for this task, word for word, runs;
//  3. in auto mode (a project setting, read on every request) everything runs:
//     the coder has the user's own access, and the turn can be undone;
//  4. anything else waits for the user, until the turn stops.
//
// Only one-time answers are given (acp turns anything else into a reject).
func (e *Engine) permit(taskID int64, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse {
	e.mu.Lock()
	l, ok := e.live[taskID]
	var turnCtx context.Context
	if ok {
		turnCtx = l.turnCtx
	}
	e.mu.Unlock()
	if !ok || turnCtx == nil {
		return acp.RejectOnce(req) // no turn is running: nobody can answer
	}

	if insideEdit(req.ToolCall, l.cwd) {
		return acp.AllowOnce(req)
	}
	key := commandKey(req.ToolCall)
	e.mu.Lock()
	allowed := l.allowed[key]
	e.mu.Unlock()
	if allowed {
		return acp.AllowOnce(req)
	}
	if p, err := e.Store.GetCodeProject(context.WithoutCancel(turnCtx), l.project); err == nil && p.AutoApprove {
		return acp.AllowOnce(req)
	}

	raw, _ := json.Marshal(req.ToolCall)
	a, err := e.Store.AddCodeApproval(context.WithoutCancel(turnCtx), store.CodeApproval{
		TaskID: taskID, ToolCallID: string(req.ToolCall.ToolCallId), Request: raw,
	})
	if err != nil {
		log.Printf("coding: task %d: storing approval: %v", taskID, err)
		return acp.RejectOnce(req)
	}
	choice := make(chan string, 1)
	e.mu.Lock()
	l.pending[a.ID] = choice
	turnID, send := l.turnID, l.emit
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(l.pending, a.ID)
		e.mu.Unlock()
	}()
	e.event(context.WithoutCancel(turnCtx), taskID, turnID, "approval", string(req.ToolCall.ToolCallId),
		map[string]any{"approvalId": a.ID, "toolCall": json.RawMessage(raw)}, send)

	select {
	case c := <-choice:
		status := "rejected"
		resp := acp.RejectOnce(req)
		if c == ChoiceAllow || c == ChoiceAllowTask {
			status, resp = "allowed", acp.AllowOnce(req)
		}
		if c == ChoiceAllowTask {
			e.mu.Lock()
			l.allowed[key] = true
			e.mu.Unlock()
		}
		if err := e.Store.DecideCodeApproval(context.WithoutCancel(turnCtx), a.ID, status, "user"); err != nil {
			log.Printf("coding: task %d: approval %d: %v", taskID, a.ID, err)
		}
		e.event(context.WithoutCancel(turnCtx), taskID, turnID, "approval_done", string(req.ToolCall.ToolCallId),
			map[string]any{"approvalId": a.ID, "status": status}, send)
		return resp
	case <-turnCtx.Done():
		if err := e.Store.DecideCodeApproval(context.Background(), a.ID, "cancelled", "user"); err != nil {
			log.Printf("coding: task %d: approval %d: %v", taskID, a.ID, err)
		}
		return acp.Cancelled()
	}
}

// Decide is the user's answer to a pending approval. One nobody is waiting
// for any more (the turn stopped, the app restarted) is store.ErrNotFound.
func (e *Engine) Decide(ctx context.Context, approvalID int64, choice string) error {
	if choice != ChoiceAllow && choice != ChoiceAllowTask && choice != ChoiceReject {
		return fmt.Errorf("coding: unknown choice %q", choice)
	}
	a, err := e.Store.GetCodeApproval(ctx, approvalID)
	if err != nil {
		return err
	}
	if a.Status != "pending" {
		return store.ErrNotFound
	}
	e.mu.Lock()
	var ch chan string
	if l, ok := e.live[a.TaskID]; ok {
		ch = l.pending[approvalID]
	}
	e.mu.Unlock()
	if ch == nil {
		// Pending in the database but no agent waiting: it went away.
		if _, err := e.Store.StaleCodeApprovals(ctx, a.TaskID); err != nil {
			return err
		}
		return store.ErrNotFound
	}
	select {
	case ch <- choice:
		return nil
	default:
		return errors.New("coding: this approval was already answered")
	}
}

// insideEdit reports an edit whose every location is inside the folder.
func insideEdit(call sdk.ToolCallUpdate, cwd string) bool {
	kind, ok := call.Kind.Value()
	if !ok || kind != sdk.ToolKindEdit {
		return false
	}
	locs, ok := call.Locations.Value()
	if !ok || len(locs) == 0 {
		return false
	}
	for _, loc := range locs {
		rel, err := filepath.Rel(cwd, loc.Path)
		if err != nil || !filepath.IsAbs(loc.Path) || !filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}

// commandKey is what "allow for this task" remembers: the exact command and
// the folder it runs in. The agent's own description of the call changes
// every time, so it is left out; any other input falls back to the whole raw
// input.
func commandKey(call sdk.ToolCallUpdate) string {
	raw, _ := call.RawInput.Value()
	var in struct {
		Command string `json:"command"`
		Workdir string `json:"workdir"`
		Cwd     string `json:"cwd"`
	}
	if json.Unmarshal(raw, &in) == nil && in.Command != "" {
		return in.Command + "\x00" + in.Workdir + in.Cwd
	}
	return strings.TrimSpace(string(raw))
}

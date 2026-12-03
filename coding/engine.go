package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
	"squad/llm/acp"
	"squad/runner"
	"squad/store"
	"squad/tools"
)

// Agent is a task's own agent: a process with a lasting session.
type Agent interface {
	llm.Model
	Open(ctx context.Context, specs []llm.ToolSpec) error
	SessionID() string
	Exited() bool // the process died; a new agent resumes the session
	Close() error
}

// AgentSetup is what NewAgent builds a task's agent from.
type AgentSetup struct {
	Task      store.CodeTask
	Project   store.Project
	Character runner.Character
	Permit    func(ctx context.Context, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse
	OnUpdate  func(n sdk.SessionNotification)
	SessionID string // resume this session; "" starts a new one
	// Seed goes first in a fresh session that replaces one that could not be
	// resumed: the goal, what happened so far, and the diff.
	Seed string
}

// ErrNewerTurn is an undo of a turn while a later one is still applied.
var ErrNewerTurn = errors.New("coding: undo the newer turn first")

// ErrTurnRunning is an undo while the task is working.
var ErrTurnRunning = errors.New("coding: wait for the turn to finish")

// shadowKeep is how long a project's snapshots outlive its last task.
const shadowKeep = 30 * 24 * time.Hour

// Engine runs coding tasks: one live agent per open task, a snapshot around
// every turn, and the approvals the agent's permission rules leave to the user.
type Engine struct {
	Store     *store.Store
	Runner    *runner.Runner
	Tools     *tools.Registry
	NewAgent  func(AgentSetup) (Agent, error)
	ShadowDir string        // agent-home/shadow
	IdleStop  time.Duration // stop an agent this long unused (15m)
	Now       func() time.Time
	// OnEnd is told once when a task ends (finish_task, fail, CloseTask). The
	// board uses it to write the card's result and move the card on.
	OnEnd func(ctx context.Context, task store.CodeTask)

	mu    sync.Mutex
	live  map[int64]*live
	turns map[int64]*sync.Mutex // one turn per task at a time
	ended map[int64]bool        // tasks already reported to OnEnd
	// active holds the tasks with a turn running, and when each last did
	// anything: the card shows it once the chat's stream is gone.
	active map[int64]time.Time
}

// turnLock is the task's turn lock: a second tab's message waits for the
// first turn, like two messages in one chat.
func (e *Engine) turnLock(taskID int64) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.turns == nil {
		e.turns = map[int64]*sync.Mutex{}
	}
	if e.turns[taskID] == nil {
		e.turns[taskID] = &sync.Mutex{}
	}
	return e.turns[taskID]
}

// live is one open task's running state.
type live struct {
	agent   Agent
	used    time.Time
	cwd     string
	project int64
	kind    string             // the agent kind running: "opencode" | "claude"
	cancel  context.CancelFunc // the running turn; nil between turns
	turnCtx context.Context
	emit    func(runner.Event)
	turnID  *int64
	allowed map[string]bool       // commands the user allowed for this task
	pending map[int64]chan string // approval id -> the user's choice
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) shadowPath(projectID int64) string {
	return filepath.Join(e.ShadowDir, strconv.FormatInt(projectID, 10)+".git")
}

// Recover runs at startup: no agent survived the restart, so approvals that
// were waiting are stale. The agent asks again after resume.
func (e *Engine) Recover(ctx context.Context) error {
	tasks, err := e.Store.OpenCodeTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if _, err := e.Store.StaleCodeApprovals(ctx, t.ID); err != nil {
			return err
		}
		if err := e.closeCutTurns(ctx, t); err != nil {
			log.Printf("coding: task %d: closing turns cut by the restart: %v", t.ID, err)
		}
	}
	return nil
}

// closeCutTurns gives a turn the restart interrupted its after snapshot (the
// folder as it is now), so its diff and undo work and it doesn't block the
// undo of earlier turns.
func (e *Engine) closeCutTurns(ctx context.Context, t store.CodeTask) error {
	turns, err := e.Store.CodeTurns(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, turn := range turns {
		if turn.AfterCommit != "" {
			continue
		}
		project, err := e.Store.GetProject(ctx, t.ProjectID)
		if err != nil {
			return err
		}
		shadow, err := OpenShadow(ctx, e.shadowPath(project.ID), project.Path)
		if err != nil {
			return err
		}
		after, err := shadow.Snapshot(ctx, fmt.Sprintf("task %d: after a turn cut by a restart", t.ID))
		if err != nil {
			return err
		}
		if err := e.Store.FinishCodeTurn(ctx, turn.ID, after); err != nil {
			return err
		}
	}
	return nil
}

// Turn runs one turn of an open task: snapshot, the agent's turn through the
// runner, snapshot again. A cancelled context (Stop) stops the turn and
// leaves the task open; the server's context outlives the browser.
func (e *Engine) Turn(ctx context.Context, task store.CodeTask, c runner.Character, input, role string, emit func(runner.Event)) (runner.Result, error) {
	lock := e.turnLock(task.ID)
	lock.Lock()
	defer lock.Unlock()
	// The task may have ended while this message waited.
	if now, err := e.Store.GetCodeTask(ctx, task.ID); err != nil {
		return runner.Result{}, err
	} else if now.Status != "open" {
		return runner.Result{}, fmt.Errorf("task #%d is %s", task.ID, now.Status)
	} else {
		task = now
	}
	e.touch(task.ID)
	defer func() {
		e.mu.Lock()
		delete(e.active, task.ID)
		e.mu.Unlock()
	}()
	safeEmit, closeEmit := turnEmitter(func(ev runner.Event) {
		e.touch(task.ID)
		emit(ev)
	})
	defer closeEmit()

	project, err := e.Store.GetProject(ctx, task.ProjectID)
	if err != nil {
		return runner.Result{}, err
	}
	if info, err := os.Stat(project.Path); err != nil || !info.IsDir() {
		return runner.Result{}, e.fail(ctx, task, safeEmit, fmt.Sprintf("The folder %s no longer exists.", project.Path))
	}
	shadow, err := OpenShadow(ctx, e.shadowPath(project.ID), project.Path)
	if err != nil {
		return runner.Result{}, err
	}
	turns, err := e.Store.CodeTurns(ctx, task.ID)
	if err != nil {
		return runner.Result{}, err
	}
	if len(turns) == 0 {
		files, size, err := shadow.Measure(ctx)
		if err != nil {
			return runner.Result{}, err
		}
		if files > MaxSnapshotFiles || size > MaxSnapshotBytes {
			return runner.Result{}, e.fail(ctx, task, safeEmit, fmt.Sprintf(
				"%d files / %d MB would be snapshotted; add ignores for the large folders and try again.", files, size>>20))
		}
	}

	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	l, err := e.agentFor(turnCtx, task, project, c, shadow, turns, safeEmit)
	if err != nil {
		return runner.Result{}, err
	}

	before, err := shadow.Snapshot(ctx, fmt.Sprintf("task %d: before turn", task.ID))
	if err != nil {
		return runner.Result{}, err
	}
	turn, err := e.Store.StartCodeTurn(ctx, task.ID, nil, before)
	if err != nil {
		return runner.Result{}, err
	}
	e.mu.Lock()
	l.cancel, l.turnCtx, l.emit, l.turnID, l.used = cancel, turnCtx, safeEmit, &turn.ID, e.now()
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		l.cancel, l.turnCtx, l.emit, l.turnID, l.used = nil, nil, nil, nil, e.now()
		e.mu.Unlock()
	}()

	res, turnErr := e.Runner.Turn(turnCtx, runner.TurnRequest{
		ConversationID: task.ConversationID, Character: c, Input: input, Role: role,
		Kind: "task", Agent: l.agent, CardID: task.CardID, BoardProject: task.ProjectID,
	}, safeEmit)

	// The agent may have changed files even when the turn failed.
	sctx := context.WithoutCancel(ctx)
	after, err := shadow.Snapshot(sctx, fmt.Sprintf("task %d: after turn", task.ID))
	if err != nil {
		return res, errors.Join(turnErr, err)
	}
	if err := e.Store.FinishCodeTurn(sctx, turn.ID, after); err != nil {
		return res, errors.Join(turnErr, err)
	}
	changed, _ := shadow.Changed(sctx, before, after)
	e.event(sctx, task.ID, &turn.ID, "turn_done", "", map[string]any{"turnId": turn.ID, "changed": len(changed)}, safeEmit)

	if id := l.agent.SessionID(); id != "" && id != task.SessionID {
		if err := e.Store.SetCodeTaskSession(sctx, task.ID, id, c.Provider, c.Model); err != nil {
			log.Printf("coding: task %d: storing session: %v", task.ID, err)
		}
	}
	if now, err := e.Store.GetCodeTask(sctx, task.ID); err == nil && now.Status != "open" {
		e.stopAgent(task.ID)
		e.event(sctx, task.ID, nil, "task_end", "", map[string]any{"status": now.Status, "summary": now.Summary}, safeEmit)
		e.notifyEnd(sctx, now)
	}
	return res, turnErr
}

// Running reports whether a turn of the task is running, and when it last
// did anything.
func (e *Engine) Running(taskID int64) (time.Time, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	at, ok := e.active[taskID]
	return at, ok
}

func (e *Engine) touch(taskID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active == nil {
		e.active = map[int64]time.Time{}
	}
	e.active[taskID] = e.now()
}

// turnEmitter serializes a turn's writes to its stream (the runner, the ACP
// reader goroutine and approvals all write) and drops any write after the
// turn returned: the HTTP response is finished by then, and a write to it
// from another goroutine would bring the app down.
func turnEmitter(emit func(runner.Event)) (send func(runner.Event), closeEmit func()) {
	var mu sync.Mutex
	closed := false
	send = func(ev runner.Event) {
		mu.Lock()
		defer mu.Unlock()
		if !closed {
			emit(ev)
		}
	}
	closeEmit = func() {
		mu.Lock()
		closed = true
		mu.Unlock()
	}
	return send, closeEmit
}

// agentFor returns the task's live agent, starting it (and resuming its
// session) when needed. A session that can't be resumed is replaced by a
// fresh one seeded with what happened so far.
func (e *Engine) agentFor(ctx context.Context, task store.CodeTask, project store.Project, c runner.Character,
	shadow *Shadow, turns []store.CodeTurn, emit func(runner.Event)) (*live, error) {
	e.mu.Lock()
	if e.live == nil {
		e.live = map[int64]*live{}
	}
	if l, ok := e.live[task.ID]; ok {
		if l.agent == nil || (!l.agent.Exited() && l.kind == c.Provider) {
			e.mu.Unlock()
			return l, nil
		}
		// The process died since the last turn, or the coder's model now
		// belongs to the other agent: start a new one.
		delete(e.live, task.ID)
		e.mu.Unlock()
		_ = l.agent.Close()
		if stored, err := e.Store.GetCodeTask(ctx, task.ID); err == nil {
			task = stored
		}
		e.mu.Lock()
	}
	l := &live{cwd: project.Path, project: project.ID, kind: c.Provider, allowed: map[string]bool{}, pending: map[int64]chan string{}, used: e.now()}
	e.live[task.ID] = l
	e.mu.Unlock()

	setup := AgentSetup{
		Task: task, Project: project, Character: c, SessionID: task.SessionID,
		Permit: func(_ context.Context, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse {
			return e.permit(task.ID, req)
		},
		OnUpdate: func(n sdk.SessionNotification) { e.onUpdate(task.ID, n) },
	}
	// A session belongs to the agent that made it: after a switch, the new
	// agent starts fresh with a summary of the task.
	switched := task.Agent != "" && task.Agent != c.Provider
	if switched {
		setup.SessionID = ""
		setup.Seed = e.seed(ctx, task, shadow, turns)
	}
	specs := e.Tools.Specs(cardTaskTools(c.Tools, task.CardID))
	agent, err := e.NewAgent(setup)
	if err == nil {
		err = agent.Open(ctx, specs)
		if errors.Is(err, acp.ErrResumeFailed) {
			_ = agent.Close()
			setup.SessionID = ""
			setup.Seed = e.seed(ctx, task, shadow, turns)
			agent, err = e.NewAgent(setup)
			if err == nil {
				err = agent.Open(ctx, specs)
			}
			if err == nil {
				e.event(ctx, task.ID, nil, "notice", "", map[string]any{"text": "Started a fresh session; earlier conversation was summarised."}, emit)
			}
		}
	}
	if err != nil {
		if agent != nil {
			_ = agent.Close()
		}
		e.mu.Lock()
		delete(e.live, task.ID)
		e.mu.Unlock()
		return nil, err
	}
	if switched {
		e.event(ctx, task.ID, nil, "notice", "", map[string]any{"text": fmt.Sprintf(
			"Switched to %s: started a fresh session with a summary of the task so far.", agentName(c.Provider))}, emit)
	}
	e.mu.Lock()
	l.agent = agent
	e.mu.Unlock()
	return l, nil
}

// seed is what a fresh session needs to carry on: the goal, one line per
// event so far, and the change since the task's first turn.
func (e *Engine) seed(ctx context.Context, task store.CodeTask, shadow *Shadow, turns []store.CodeTurn) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are continuing coding task #%d. Goal: %s\n", task.ID, task.Goal)
	if events, err := e.Store.CodeEvents(ctx, task.ID); err == nil && len(events) > 0 {
		b.WriteString("\nWhat happened so far:\n")
		for _, ev := range events {
			fmt.Fprintf(&b, "- %s %s\n", ev.Kind, eventTitle(ev.Payload))
		}
	}
	if len(turns) > 0 {
		if now, err := shadow.Snapshot(ctx, fmt.Sprintf("task %d: reseed", task.ID)); err == nil {
			if diff, err := shadow.Diff(ctx, turns[0].BeforeCommit, now); err == nil && diff != "" {
				const maxDiff = 20000
				if len(diff) > maxDiff {
					diff = diff[:maxDiff] + "\n… (diff cut)"
				}
				b.WriteString("\nChanges made so far:\n" + diff)
			}
		}
	}
	return b.String()
}

func eventTitle(payload json.RawMessage) string {
	var p struct {
		Title string `json:"title"`
		Kind  string `json:"kind"`
	}
	_ = json.Unmarshal(payload, &p)
	return strings.TrimSpace(p.Kind + " " + p.Title)
}

// fail ends the task as failed with a reason the user sees.
func (e *Engine) fail(ctx context.Context, task store.CodeTask, emit func(runner.Event), reason string) error {
	if err := e.Store.EndCodeTask(ctx, task.ID, "failed", reason); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	e.stopAgent(task.ID)
	e.event(ctx, task.ID, nil, "task_end", "", map[string]any{"status": "failed", "summary": reason}, emit)
	if failed, err := e.Store.GetCodeTask(ctx, task.ID); err == nil {
		e.notifyEnd(ctx, failed)
	}
	return errors.New(reason)
}

// notifyEnd reports a task's end to the board once, however many paths saw it.
func (e *Engine) notifyEnd(ctx context.Context, task store.CodeTask) {
	e.mu.Lock()
	if e.ended == nil {
		e.ended = map[int64]bool{}
	}
	if e.ended[task.ID] {
		e.mu.Unlock()
		return
	}
	e.ended[task.ID] = true
	e.mu.Unlock()
	if e.OnEnd != nil {
		e.OnEnd(ctx, task)
	}
}

// event stores one feed entry and streams it.
func (e *Engine) event(ctx context.Context, taskID int64, turnID *int64, kind, toolCallID string, payload any, emit func(runner.Event)) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	stored, err := e.Store.AddCodeEvent(ctx, store.CodeEvent{TaskID: taskID, TurnID: turnID, Kind: kind, ToolCallID: toolCallID, Payload: raw})
	if err != nil {
		log.Printf("coding: task %d: storing %s event: %v", taskID, kind, err)
	}
	if emit == nil {
		return
	}
	data, _ := json.Marshal(map[string]any{
		"kind": kind, "taskId": taskID, "turnId": turnID, "toolCallId": toolCallID, "eventId": stored.ID, "payload": json.RawMessage(raw),
	})
	emit(runner.Event{Type: "task", Data: data})
}

// onUpdate keeps the agent's tool calls for the feed. Text streams through
// the runner as usual.
func (e *Engine) onUpdate(taskID int64, n sdk.SessionNotification) {
	var kind, id string
	var payload any
	switch {
	case n.Update.ToolCall != nil:
		kind, id, payload = "tool_call", string(n.Update.ToolCall.ToolCallId), n.Update.ToolCall
	case n.Update.ToolCallUpdate != nil:
		kind, id, payload = "tool_update", string(n.Update.ToolCallUpdate.ToolCallId), n.Update.ToolCallUpdate
	default:
		return
	}
	e.mu.Lock()
	var turnID *int64
	var emit func(runner.Event)
	if l, ok := e.live[taskID]; ok {
		turnID, emit = l.turnID, l.emit
	}
	e.mu.Unlock()
	e.event(context.Background(), taskID, turnID, kind, id, payload, emit)
}

// Stop cancels the task's running turn. The task stays open.
func (e *Engine) Stop(taskID int64) {
	e.mu.Lock()
	var cancel context.CancelFunc
	if l, ok := e.live[taskID]; ok {
		cancel = l.cancel
	}
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// stopAgent cancels a running turn and stops the agent process.
func (e *Engine) stopAgent(taskID int64) {
	e.mu.Lock()
	l, ok := e.live[taskID]
	delete(e.live, taskID)
	e.mu.Unlock()
	if !ok {
		return
	}
	if l.cancel != nil {
		l.cancel()
	}
	if l.agent != nil {
		if err := l.agent.Close(); err != nil {
			log.Printf("coding: task %d: stopping agent: %v", taskID, err)
		}
	}
}

// CloseTask ends a task (the user's Close, or done) and stops its agent.
func (e *Engine) CloseTask(ctx context.Context, taskID int64, status string) error {
	e.stopAgent(taskID)
	if err := e.Store.EndCodeTask(ctx, taskID, status, ""); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	_, err := e.Store.StaleCodeApprovals(ctx, taskID)
	if closed, gerr := e.Store.GetCodeTask(ctx, taskID); gerr == nil && closed.Status != "open" {
		e.notifyEnd(ctx, closed)
	}
	return err
}

// Reap stops agents unused for IdleStop and deletes a project's snapshots
// 30 days after its last task ended.
func (e *Engine) Reap(now time.Time) {
	idle := e.IdleStop
	if idle <= 0 {
		idle = 15 * time.Minute
	}
	e.mu.Lock()
	var stale []int64
	for id, l := range e.live {
		if l.cancel == nil && !now.Before(l.used.Add(idle)) {
			stale = append(stale, id)
		}
	}
	e.mu.Unlock()
	for _, id := range stale {
		e.stopAgent(id)
	}

	entries, err := os.ReadDir(e.ShadowDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("coding: reading %s: %v", e.ShadowDir, err)
		}
		return
	}
	for _, entry := range entries {
		id, err := strconv.ParseInt(strings.TrimSuffix(entry.Name(), ".git"), 10, 64)
		if err != nil || !strings.HasSuffix(entry.Name(), ".git") {
			continue
		}
		ended, open, err := e.Store.LastCodeTaskEnd(context.Background(), id)
		if err != nil || open || ended.IsZero() || now.Sub(ended) < shadowKeep {
			continue
		}
		if err := os.RemoveAll(e.shadowPath(id)); err != nil {
			log.Printf("coding: removing old snapshots of project %d: %v", id, err)
		}
	}
}

// turnShadow loads a turn with its task's shadow repo.
func (e *Engine) turnShadow(ctx context.Context, turnID int64) (store.CodeTurn, store.CodeTask, *Shadow, error) {
	turn, err := e.Store.GetCodeTurn(ctx, turnID)
	if err != nil {
		return turn, store.CodeTask{}, nil, err
	}
	task, err := e.Store.GetCodeTask(ctx, turn.TaskID)
	if err != nil {
		return turn, task, nil, err
	}
	project, err := e.Store.GetProject(ctx, task.ProjectID)
	if err != nil {
		return turn, task, nil, err
	}
	if turn.AfterCommit == "" {
		return turn, task, nil, ErrTurnRunning
	}
	shadow, err := OpenShadow(ctx, e.shadowPath(project.ID), project.Path)
	return turn, task, shadow, err
}

// CardDiff is the newest task the card ran, from its first finished snapshot
// to its last: a reviewer needs the whole task's change, not only the final
// turn (a coder often calls finish_task after a turn that edits nothing).
// Empty when the card has no finished coding turn.
func (e *Engine) CardDiff(ctx context.Context, cardID int64) (string, error) {
	tasks, err := e.Store.CardTasks(ctx, cardID)
	if err != nil {
		return "", err
	}
	for i := len(tasks) - 1; i >= 0; i-- {
		turns, err := e.Store.CodeTurns(ctx, tasks[i].ID)
		if err != nil {
			continue
		}
		var before, after string
		for _, turn := range turns {
			if before == "" && turn.BeforeCommit != "" {
				before = turn.BeforeCommit
			}
			if turn.AfterCommit != "" {
				after = turn.AfterCommit
			}
		}
		if before == "" || after == "" {
			continue
		}
		project, err := e.Store.GetProject(ctx, tasks[i].ProjectID)
		if err != nil {
			continue
		}
		shadow, err := OpenShadow(ctx, e.shadowPath(project.ID), project.Path)
		if err != nil {
			return "", err
		}
		return shadow.Diff(ctx, before, after)
	}
	return "", nil
}

// Diff is one turn's change.
func (e *Engine) Diff(ctx context.Context, turnID int64) (string, error) {
	turn, _, shadow, err := e.turnShadow(ctx, turnID)
	if err != nil {
		return "", err
	}
	return shadow.Diff(ctx, turn.BeforeCommit, turn.AfterCommit)
}

// UndoFile is one file an undo would restore.
type UndoFile struct {
	Path    string `json:"path"`
	ByAgent bool   `json:"byAgent"` // an edit tool call named it; else it changed during the turn
}

// UndoPreview lists what undoing a turn would restore.
func (e *Engine) UndoPreview(ctx context.Context, turnID int64) ([]UndoFile, error) {
	turn, task, shadow, err := e.turnShadow(ctx, turnID)
	if err != nil {
		return nil, err
	}
	changed, err := shadow.Changed(ctx, turn.BeforeCommit, turn.AfterCommit)
	if err != nil {
		return nil, err
	}
	edited, err := e.editedPaths(ctx, task.ID, turn.ID, shadow.WorkTree)
	if err != nil {
		return nil, err
	}
	out := make([]UndoFile, 0, len(changed))
	for _, p := range changed {
		out = append(out, UndoFile{Path: p, ByAgent: edited[p]})
	}
	return out, nil
}

// editedPaths are the folder-relative paths the turn's edit tool calls named.
func (e *Engine) editedPaths(ctx context.Context, taskID, turnID int64, root string) (map[string]bool, error) {
	events, err := e.Store.CodeEvents(ctx, taskID)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, ev := range events {
		if ev.TurnID == nil || *ev.TurnID != turnID || (ev.Kind != "tool_call" && ev.Kind != "tool_update") {
			continue
		}
		var p struct {
			Kind      string `json:"kind"`
			Locations []struct {
				Path string `json:"path"`
			} `json:"locations"`
		}
		if json.Unmarshal(ev.Payload, &p) != nil || p.Kind != string(sdk.ToolKindEdit) {
			continue
		}
		for _, loc := range p.Locations {
			if rel, err := filepath.Rel(root, loc.Path); err == nil && filepath.IsLocal(rel) {
				out[filepath.ToSlash(rel)] = true
			}
		}
	}
	return out, nil
}

// Undo restores the listed files of a turn. Turns are undone newest first,
// and never while the task is working.
func (e *Engine) Undo(ctx context.Context, turnID int64, paths []string) (UndoResult, error) {
	turn, task, shadow, err := e.turnShadow(ctx, turnID)
	if err != nil {
		return UndoResult{}, err
	}
	e.mu.Lock()
	running := false
	if l, ok := e.live[task.ID]; ok {
		running = l.cancel != nil
	}
	e.mu.Unlock()
	if running {
		return UndoResult{}, ErrTurnRunning
	}
	if turn.UndoneAt != nil {
		return UndoResult{}, errors.New("coding: this turn is already undone")
	}
	turns, err := e.Store.CodeTurns(ctx, task.ID)
	if err != nil {
		return UndoResult{}, err
	}
	if slices.ContainsFunc(turns, func(t store.CodeTurn) bool { return t.ID > turn.ID && t.UndoneAt == nil }) {
		return UndoResult{}, ErrNewerTurn
	}
	changed, err := shadow.Changed(ctx, turn.BeforeCommit, turn.AfterCommit)
	if err != nil {
		return UndoResult{}, err
	}
	for _, p := range paths {
		if !slices.Contains(changed, p) {
			return UndoResult{}, fmt.Errorf("coding: %s was not changed by this turn", p)
		}
	}
	res, err := shadow.Undo(ctx, turn.BeforeCommit, turn.AfterCommit, paths)
	if err != nil {
		return res, err
	}
	return res, e.Store.MarkCodeTurnUndone(ctx, turn.ID)
}

// OpenTask is the chat's open task, if it has one.
// Project is a registered project, for the coder's chat prompt.
func (e *Engine) Project(ctx context.Context, id int64) (store.Project, error) {
	return e.Store.GetProject(ctx, id)
}

func (e *Engine) OpenTask(ctx context.Context, conversationID string) (store.CodeTask, bool, error) {
	t, err := e.Store.OpenCodeTask(ctx, conversationID)
	if errors.Is(err, store.ErrNotFound) {
		return store.CodeTask{}, false, nil
	}
	return t, err == nil, err
}

// Shutdown stops every agent process when the app exits. Their sessions stay
// stored, so the tasks resume on the next message.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	ids := make([]int64, 0, len(e.live))
	for id := range e.live {
		ids = append(ids, id)
	}
	e.mu.Unlock()
	for _, id := range ids {
		e.stopAgent(id)
	}
}

// cardTaskTools adds the board tools a card's coding task may call. finish_card
// is not here: a coder's finish_task is the card's finish, and the runner
// offers the same tools in its contextual allowlist.
func cardTaskTools(names []string, cardID int64) []string {
	if cardID == 0 {
		return names
	}
	out := slices.Clone(names)
	for _, name := range []string{"create_card", "send_back"} {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// agentName is an agent kind as the user knows it.
func agentName(kind string) string {
	if kind == "claude" {
		return "Claude"
	}
	return "OpenCode"
}

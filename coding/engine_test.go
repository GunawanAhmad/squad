package coding

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
	"squad/llm/acp"
	"squad/runner"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

// fakeAgent is a task's agent without a process: Stream runs the test's
// script, which may touch the folder, send updates and ask permission.
type fakeAgent struct {
	setup   AgentSetup
	openErr error
	stream  func(ctx context.Context, fa *fakeAgent, req llm.Request) (llm.Response, error)

	mu      sync.Mutex
	exited  bool
	opened  int
	closed  int
	answers []sdk.RequestPermissionResponse
	reqs    []llm.Request
}

func (fa *fakeAgent) Open(context.Context, []llm.ToolSpec) error {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	fa.opened++
	return fa.openErr
}

func (fa *fakeAgent) SessionID() string {
	if fa.setup.SessionID != "" {
		return fa.setup.SessionID
	}
	return "ses_new"
}

func (fa *fakeAgent) Exited() bool {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return fa.exited
}

func (fa *fakeAgent) Close() error {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	fa.closed++
	return nil
}

func (fa *fakeAgent) Stream(ctx context.Context, req llm.Request, _ func(string)) (llm.Response, error) {
	fa.mu.Lock()
	fa.reqs = append(fa.reqs, req)
	fa.mu.Unlock()
	if fa.stream == nil {
		return llm.Response{Text: "ok"}, nil
	}
	return fa.stream(ctx, fa, req)
}

// ask sends a permission request through the engine's Permit and records
// the answer.
func (fa *fakeAgent) ask(kind sdk.ToolKind, raw string, paths ...string) sdk.RequestPermissionResponse {
	var locs []sdk.ToolCallLocation
	for _, p := range paths {
		locs = append(locs, sdk.ToolCallLocation{Path: p})
	}
	req := sdk.RequestPermissionRequest{
		ToolCall: sdk.ToolCallUpdate{
			ToolCallId: "tc1", Kind: sdk.PatchSet(kind), Locations: sdk.PatchSet(locs),
			RawInput: sdk.PatchSet(json.RawMessage(raw)), Title: sdk.PatchSet("call"),
		},
		Options: []sdk.PermissionOption{
			{OptionId: "once", Kind: sdk.PermissionOptionKindAllowOnce},
			{OptionId: "always", Kind: sdk.PermissionOptionKindAllowAlways},
			{OptionId: "reject", Kind: sdk.PermissionOptionKindRejectOnce},
		},
	}
	resp := fa.setup.Permit(context.Background(), req)
	fa.mu.Lock()
	fa.answers = append(fa.answers, resp)
	fa.mu.Unlock()
	return resp
}

func (fa *fakeAgent) counts() (opened, closed int) {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return fa.opened, fa.closed
}

type rig struct {
	t       *testing.T
	db      *store.Store
	e       *Engine
	project store.Project
	task    store.CodeTask
	char    runner.Character

	mu     sync.Mutex
	agents []*fakeAgent
	next   func(setup AgentSetup) *fakeAgent // nil: a plain fake
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db := storetest.New(t)
	ctx := context.Background()
	folder := t.TempDir()
	p, err := db.CreateProject(ctx, store.Project{Name: "p", Path: folder}, []string{"dev"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CreateCodeTask(ctx, store.CodeTask{CharacterID: "dev", ProjectID: p.ID, Mode: "direct", Goal: "fix the login", Cwd: folder})
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.New()
	Register(reg)
	r := &rig{t: t, db: db, project: p, task: task,
		char: runner.Character{ID: "dev", Name: "Dev", Provider: "opencode", Model: "m", Coding: true, Tools: []string{"start_task", "finish_task"}}}
	r.e = r.engine(reg)
	return r
}

func (r *rig) engine(reg *tools.Registry) *Engine {
	turns := runner.New(runner.Config{
		Store: r.db, Tools: reg, DB: r.db,
		Models: map[string]llm.Model{"opencode": llm.NewFake()},
	})
	return &Engine{
		Store: r.db, Runner: turns, Tools: reg,
		ShadowDir: filepath.Join(r.t.TempDir(), "shadow"),
		IdleStop:  15 * time.Minute,
		NewAgent: func(s AgentSetup) (Agent, error) {
			var fa *fakeAgent
			if r.next != nil {
				fa = r.next(s)
			} else {
				fa = &fakeAgent{}
			}
			fa.setup = s
			r.mu.Lock()
			r.agents = append(r.agents, fa)
			r.mu.Unlock()
			return fa, nil
		},
	}
}

func (r *rig) agent(i int) *fakeAgent {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.agents) {
		r.t.Fatalf("agent %d not made (%d made)", i, len(r.agents))
	}
	return r.agents[i]
}

func (r *rig) turn(ctx context.Context, input string) ([]runner.Event, error) {
	r.t.Helper()
	task, err := r.db.GetCodeTask(context.Background(), r.task.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	var mu sync.Mutex
	var events []runner.Event
	_, err = r.e.Turn(ctx, task, r.char, input, "user", func(ev runner.Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	mu.Lock()
	defer mu.Unlock()
	return events, err
}

func taskEvents(events []runner.Event) []string {
	var kinds []string
	for _, ev := range events {
		if ev.Type != "task" {
			continue
		}
		var d struct {
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(ev.Data, &d)
		kinds = append(kinds, d.Kind)
	}
	return kinds
}

func hasKind(events []runner.Event, kind string) bool {
	for _, k := range taskEvents(events) {
		if k == kind {
			return true
		}
	}
	return false
}

func (r *rig) status() string {
	r.t.Helper()
	task, err := r.db.GetCodeTask(context.Background(), r.task.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return task.Status
}

func (r *rig) waitPending() store.CodeApproval {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, err := r.db.PendingCodeApprovals(context.Background(), r.task.ID)
		if err != nil {
			r.t.Fatal(err)
		}
		if len(list) > 0 {
			return list[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("no pending approval")
	return store.CodeApproval{}
}

func approvalStatus(t *testing.T, db *store.Store, id int64) store.CodeApproval {
	t.Helper()
	a, err := db.GetCodeApproval(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func writes(dir, name, content string) func(context.Context, *fakeAgent, llm.Request) (llm.Response, error) {
	return func(context.Context, *fakeAgent, llm.Request) (llm.Response, error) {
		return llm.Response{Text: "done"}, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
	}
}

func TestTurnSnapshotsAndRecordsTurn(t *testing.T) {
	r := newRig(t)
	r.next = func(AgentSetup) *fakeAgent { return &fakeAgent{stream: writes(r.project.Path, "a.go", "package a")} }
	events, err := r.turn(context.Background(), "go")
	if err != nil {
		t.Fatal(err)
	}
	turns, err := r.db.CodeTurns(context.Background(), r.task.ID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("turns: %v %+v", err, turns)
	}
	if turns[0].BeforeCommit == "" || turns[0].AfterCommit == "" || turns[0].BeforeCommit == turns[0].AfterCommit {
		t.Fatalf("turn commits: %+v", turns[0])
	}
	diff, err := r.e.Diff(context.Background(), turns[0].ID)
	if err != nil || !strings.Contains(diff, "a.go") {
		t.Fatalf("diff: %v\n%s", err, diff)
	}
	if !hasKind(events, "turn_done") {
		t.Fatalf("events: %v", taskEvents(events))
	}
	task, _ := r.db.GetCodeTask(context.Background(), r.task.ID)
	if task.SessionID != "ses_new" {
		t.Fatalf("session id not stored: %+v", task)
	}
}

func TestTurnFolderGoneFailsTask(t *testing.T) {
	r := newRig(t)
	if err := os.RemoveAll(r.project.Path); err != nil {
		t.Fatal(err)
	}
	events, err := r.turn(context.Background(), "go")
	if err == nil {
		t.Fatal("no error")
	}
	if r.status() != "failed" || !hasKind(events, "task_end") {
		t.Fatalf("status %q events %v", r.status(), taskEvents(events))
	}
}

func TestTurnSizeGuard(t *testing.T) {
	r := newRig(t)
	old := MaxSnapshotFiles
	MaxSnapshotFiles = 1
	t.Cleanup(func() { MaxSnapshotFiles = old })
	for _, n := range []string{"a", "b"} {
		write(t, r.project.Path, n, "x")
	}
	_, err := r.turn(context.Background(), "go")
	if err == nil {
		t.Fatal("no error")
	}
	task, _ := r.db.GetCodeTask(context.Background(), r.task.ID)
	if task.Status != "failed" || !strings.Contains(task.Summary, "add ignores for the large folders") {
		t.Fatalf("task: %+v", task)
	}
}

func TestEditInsideWorkspaceAutoAllowed(t *testing.T) {
	r := newRig(t)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			fa.ask(sdk.ToolKindEdit, `{"filePath":"x.go"}`, filepath.Join(r.project.Path, "x.go"))
			return llm.Response{Text: "ok"}, nil
		}}
	}
	if _, err := r.turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	a := r.agent(0)
	if len(a.answers) != 1 || a.answers[0].Outcome.Selected == nil || a.answers[0].Outcome.Selected.OptionId != "once" {
		t.Fatalf("answers: %+v", a.answers)
	}
	list, _ := r.db.PendingCodeApprovals(context.Background(), r.task.ID)
	if len(list) != 0 {
		t.Fatalf("approval rows: %+v", list)
	}
}

func TestEditOutsideWorkspaceWaitsForUser(t *testing.T) {
	r := newRig(t)
	done := make(chan sdk.RequestPermissionResponse, 1)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			done <- fa.ask(sdk.ToolKindEdit, `{"filePath":"/etc/x"}`, "/etc/x")
			return llm.Response{Text: "ok"}, nil
		}}
	}
	go func() { _, _ = r.turn(context.Background(), "go") }()
	a := r.waitPending()
	if err := r.e.Decide(context.Background(), a.ID, "reject"); err != nil {
		t.Fatal(err)
	}
	if resp := <-done; resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "reject" {
		t.Fatalf("answer: %+v", resp.Outcome)
	}
}

func TestCommandWaitsForUser(t *testing.T) {
	r := newRig(t)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			fa.ask(sdk.ToolKindExecute, `{"command":"ls"}`)
			return llm.Response{Text: "ok"}, nil
		}}
	}
	turnDone := make(chan []runner.Event, 1)
	go func() {
		events, _ := r.turn(context.Background(), "go")
		turnDone <- events
	}()
	a := r.waitPending()
	if err := r.e.Decide(context.Background(), a.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	events := <-turnDone
	if ans := r.agent(0).answers; len(ans) != 1 || ans[0].Outcome.Selected.OptionId != "once" {
		t.Fatalf("answers: %+v", ans)
	}
	got := approvalStatus(t, r.db, a.ID)
	if got.Status != "allowed" || got.DecidedBy != "user" {
		t.Fatalf("approval: %+v", got)
	}
	if !hasKind(events, "approval") || !hasKind(events, "approval_done") {
		t.Fatalf("events: %v", taskEvents(events))
	}
}

func TestAllowForTask(t *testing.T) {
	r := newRig(t)
	second := make(chan sdk.RequestPermissionResponse, 1)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			fa.ask(sdk.ToolKindExecute, `{"command":"go test ./..."}`)
			second <- fa.ask(sdk.ToolKindExecute, `{"command":"go test ./..."}`)
			return llm.Response{Text: "ok"}, nil
		}}
	}
	go func() { _, _ = r.turn(context.Background(), "go") }()
	a := r.waitPending()
	if err := r.e.Decide(context.Background(), a.ID, "allow_task"); err != nil {
		t.Fatal(err)
	}
	if resp := <-second; resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "once" {
		t.Fatalf("second answer: %+v", resp.Outcome)
	}
	list, _ := r.db.PendingCodeApprovals(context.Background(), r.task.ID)
	if len(list) != 0 {
		t.Fatalf("a second approval was stored: %+v", list)
	}
}

func TestStopCancelsPending(t *testing.T) {
	r := newRig(t)
	answered := make(chan sdk.RequestPermissionResponse, 1)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(ctx context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			answered <- fa.ask(sdk.ToolKindExecute, `{"command":"rm -rf /"}`)
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}}
	}
	ended := make(chan struct{})
	go func() { _, _ = r.turn(context.Background(), "go"); close(ended) }()
	a := r.waitPending()
	r.e.Stop(r.task.ID)
	if resp := <-answered; resp.Outcome.Cancelled == nil {
		t.Fatalf("answer: %+v, want cancelled", resp.Outcome)
	}
	<-ended // the turn's last snapshot writes into the test's temp dir
	if got := approvalStatus(t, r.db, a.ID); got.Status != "cancelled" {
		t.Fatalf("approval: %+v", got)
	}
	if r.status() != "open" {
		t.Fatalf("task status %q", r.status())
	}
}

func TestContextCancelKeepsTaskOpen(t *testing.T) {
	r := newRig(t)
	block := true
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(ctx context.Context, _ *fakeAgent, _ llm.Request) (llm.Response, error) {
			if block {
				block = false
				<-ctx.Done()
				return llm.Response{}, ctx.Err()
			}
			return llm.Response{Text: "back"}, nil
		}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel() // the browser went away
	}()
	if _, err := r.turn(ctx, "go"); err == nil {
		t.Fatal("cancelled turn returned no error")
	}
	if r.status() != "open" {
		t.Fatalf("status %q", r.status())
	}
	if _, err := r.turn(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	n := len(r.agents)
	r.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d agents made, want the same one reused", n)
	}
}

func TestRestartResumesSession(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.db.SetCodeTaskSession(ctx, r.task.ID, "ses_9", "opencode", "m"); err != nil {
		t.Fatal(err)
	}
	a, err := r.db.AddCodeApproval(ctx, store.CodeApproval{TaskID: r.task.ID, ToolCallID: "t", Request: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got := approvalStatus(t, r.db, a.ID); got.Status != "stale" {
		t.Fatalf("approval after recover: %+v", got)
	}
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	if got := r.agent(0).setup.SessionID; got != "ses_9" {
		t.Fatalf("agent session %q, want ses_9", got)
	}
}

func TestResumeFailureReseeds(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.db.SetCodeTaskSession(ctx, r.task.ID, "ses_old", "opencode", "m"); err != nil {
		t.Fatal(err)
	}
	made := 0
	r.next = func(AgentSetup) *fakeAgent {
		made++
		if made == 1 {
			return &fakeAgent{openErr: acp.ErrResumeFailed}
		}
		return &fakeAgent{}
	}
	events, err := r.turn(ctx, "go")
	if err != nil {
		t.Fatal(err)
	}
	fresh := r.agent(1)
	if fresh.setup.SessionID != "" || !strings.Contains(fresh.setup.Seed, "fix the login") {
		t.Fatalf("fresh agent setup: session %q seed %q", fresh.setup.SessionID, fresh.setup.Seed)
	}
	if _, closed := r.agent(0).counts(); closed != 1 {
		t.Fatal("failed agent not closed")
	}
	if !hasKind(events, "notice") {
		t.Fatalf("events: %v", taskEvents(events))
	}
}

func TestFinishTaskClosesAgent(t *testing.T) {
	r := newRig(t)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(ctx context.Context, _ *fakeAgent, req llm.Request) (llm.Response, error) {
			if _, err := req.Exec(ctx, "", llm.ToolCall{Name: "finish_task", Arguments: `{"summary":"fixed it"}`}); err != nil {
				return llm.Response{}, err
			}
			return llm.Response{Text: "done"}, nil
		}}
	}
	events, err := r.turn(context.Background(), "go")
	if err != nil {
		t.Fatal(err)
	}
	if r.status() != "done" {
		t.Fatalf("status %q", r.status())
	}
	if _, closed := r.agent(0).counts(); closed != 1 {
		t.Fatal("agent not closed")
	}
	if !hasKind(events, "task_end") {
		t.Fatalf("events: %v", taskEvents(events))
	}
}

func TestCardDiffCoversTheWholeTask(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.db.EndCodeTask(ctx, r.task.ID, "closed", ""); err != nil {
		t.Fatal(err)
	}
	cols, err := r.db.BoardColumns(ctx, r.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var doing int64
	for _, c := range cols {
		if c.Name == "Doing" {
			doing = c.ID
		}
	}
	card, err := r.db.CreateCard(ctx, store.Card{
		ProjectID: r.project.ID, ColumnID: doing, Title: "Change the file", Assignee: "dev", CreatedBy: "me",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := r.db.CreateCodeTask(ctx, store.CodeTask{
		CharacterID: "dev", ProjectID: r.project.ID, CardID: card.ID,
		Mode: "direct", Goal: card.Title, Cwd: r.project.Path,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.task = task
	calls := 0
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(context.Context, *fakeAgent, llm.Request) (llm.Response, error) {
			calls++
			name, body := "hello.txt", "hello\n"
			if calls > 1 {
				name, body = "bye.txt", "bye\n"
			}
			if err := os.WriteFile(filepath.Join(r.project.Path, name), []byte(body), 0o644); err != nil {
				return llm.Response{}, err
			}
			return llm.Response{Text: "wrote it"}, nil
		}}
	}
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	// A second turn edits another file. The reviewer must see both, not only
	// the newest turn.
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	diff, err := r.e.CardDiff(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "hello.txt") || !strings.Contains(diff, "bye.txt") {
		t.Fatalf("the card diff lost an earlier turn: %q", diff)
	}
}

func TestTaskEndNotifiesOnEndOnce(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	var ended []int64
	r.e.OnEnd = func(_ context.Context, task store.CodeTask) {
		mu.Lock()
		ended = append(ended, task.ID)
		mu.Unlock()
	}
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(ctx context.Context, _ *fakeAgent, req llm.Request) (llm.Response, error) {
			if _, err := req.Exec(ctx, "", llm.ToolCall{Name: "finish_task", Arguments: `{"summary":"fixed it"}`}); err != nil {
				return llm.Response{}, err
			}
			return llm.Response{Text: "done"}, nil
		}}
	}
	if _, err := r.turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if err := r.e.CloseTask(context.Background(), r.task.ID, "closed"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ended) != 1 || ended[0] != r.task.ID {
		t.Fatalf("OnEnd calls: %v (want once for task %d)", ended, r.task.ID)
	}
}

func TestReapStopsIdleAgent(t *testing.T) {
	r := newRig(t)
	if _, err := r.turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	r.e.Reap(time.Now().Add(14 * time.Minute))
	if _, closed := r.agent(0).counts(); closed != 0 {
		t.Fatal("closed before 15 minutes")
	}
	r.e.Reap(time.Now().Add(16 * time.Minute))
	if _, closed := r.agent(0).counts(); closed != 1 {
		t.Fatal("idle agent not closed")
	}
	if r.status() != "open" {
		t.Fatalf("status %q", r.status())
	}
}

func TestReapPrunesOldShadow(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	if err := r.e.CloseTask(ctx, r.task.ID, "closed"); err != nil {
		t.Fatal(err)
	}
	dir := r.e.shadowPath(r.project.ID)
	r.e.Reap(time.Now().Add(29 * 24 * time.Hour))
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("shadow removed too early: %v", err)
	}
	r.e.Reap(time.Now().Add(31 * 24 * time.Hour))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("shadow kept after 30 days: %v", err)
	}
}

func TestUndoOrder(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	n := 0
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(context.Context, *fakeAgent, llm.Request) (llm.Response, error) {
			n++
			return llm.Response{Text: "ok"}, os.WriteFile(filepath.Join(r.project.Path, "a.go"), []byte{byte('0' + n)}, 0o644)
		}}
	}
	for i := 0; i < 2; i++ {
		if _, err := r.turn(ctx, "go"); err != nil {
			t.Fatal(err)
		}
	}
	turns, _ := r.db.CodeTurns(ctx, r.task.ID)
	if _, err := r.e.Undo(ctx, turns[0].ID, []string{"a.go"}); !errors.Is(err, ErrNewerTurn) {
		t.Fatalf("undo first: %v, want ErrNewerTurn", err)
	}
	if _, err := r.e.Undo(ctx, turns[1].ID, []string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.Undo(ctx, turns[0].ID, []string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.project.Path, "a.go")); !os.IsNotExist(err) {
		t.Fatalf("a.go after undoing both turns: %v", err)
	}
}

func TestUndoPreviewMarksAgentFiles(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(context.Context, *fakeAgent, llm.Request) (llm.Response, error) {
			path := filepath.Join(r.project.Path, "a.go")
			// The edit tool call, as the agent reports it.
			r.agent(0).setup.OnUpdate(sdk.SessionNotification{Update: sdk.SessionUpdate{ToolCall: &sdk.SessionUpdateToolCall{
				ToolCallId: "t1", Title: "write", Kind: sdk.ToolKindEdit, Locations: []sdk.ToolCallLocation{{Path: path}},
			}}})
			if err := os.WriteFile(path, []byte("a"), 0o644); err != nil {
				return llm.Response{}, err
			}
			// A side effect of a command.
			return llm.Response{Text: "ok"}, os.WriteFile(filepath.Join(r.project.Path, "go.sum"), []byte("s"), 0o644)
		}}
	}
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	turns, _ := r.db.CodeTurns(ctx, r.task.ID)
	files, err := r.e.UndoPreview(ctx, turns[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []UndoFile{{Path: "a.go", ByAgent: true}, {Path: "go.sum", ByAgent: false}}
	if len(files) != 2 || files[0] != want[0] || files[1] != want[1] {
		t.Fatalf("preview = %+v, want %+v", files, want)
	}
}

func TestEngineOpenTask(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	task, open, err := r.e.OpenTask(ctx, r.task.ConversationID)
	if err != nil || !open || task.ID != r.task.ID {
		t.Fatalf("open task: %v %v %+v", err, open, task)
	}
	if _, open, err := r.e.OpenTask(ctx, "other"); err != nil || open {
		t.Fatalf("other chat: %v %v", err, open)
	}
}

func TestShutdownClosesAgents(t *testing.T) {
	r := newRig(t)
	if _, err := r.turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	r.e.Shutdown()
	if _, closed := r.agent(0).counts(); closed != 1 {
		t.Fatal("agent left running at shutdown")
	}
}

func TestRecoverClosesTurnCutByRestart(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.next = func(AgentSetup) *fakeAgent { return &fakeAgent{stream: writes(r.project.Path, "a.go", "1")} }
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	turns, _ := r.db.CodeTurns(ctx, r.task.ID)
	// The app died mid-turn: a turn row with no after snapshot.
	cut, err := r.db.StartCodeTurn(ctx, r.task.ID, nil, turns[0].AfterCommit)
	if err != nil {
		t.Fatal(err)
	}
	write(t, r.project.Path, "b.go", "half done")
	restarted := r.engine(r.e.Tools)
	restarted.ShadowDir = r.e.ShadowDir
	if err := restarted.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := r.db.GetCodeTurn(ctx, cut.ID)
	if got.AfterCommit == "" {
		t.Fatal("cut turn still open after Recover")
	}
	if _, err := r.e.Undo(ctx, cut.ID, []string{"b.go"}); err != nil {
		t.Fatalf("undo of the cut turn: %v", err)
	}
	if _, err := r.e.Undo(ctx, turns[0].ID, []string{"a.go"}); err != nil {
		t.Fatalf("undo of the earlier turn: %v", err)
	}
}

func TestDeadAgentIsResumed(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	first := r.agent(0)
	first.mu.Lock()
	first.exited = true // the process died between turns
	first.mu.Unlock()
	if _, err := r.turn(ctx, "again"); err != nil {
		t.Fatal(err)
	}
	if _, closed := first.counts(); closed != 1 {
		t.Fatal("dead agent not closed")
	}
	if got := r.agent(1).setup.SessionID; got != "ses_new" {
		t.Fatalf("new agent resumes %q, want the stored ses_new", got)
	}
}

func TestTurnsOnOneTaskDoNotOverlap(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	active, most := 0, 0
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(context.Context, *fakeAgent, llm.Request) (llm.Response, error) {
			mu.Lock()
			active++
			most = max(most, active)
			mu.Unlock()
			time.Sleep(100 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
			return llm.Response{Text: "ok"}, nil
		}}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.turn(context.Background(), "go") // two tabs at once
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if most != 1 {
		t.Fatalf("%d turns ran at once", most)
	}
	r.mu.Lock()
	n := len(r.agents)
	r.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d agents started for one task", n)
	}
}

func TestUndoOnlyTouchesTheTurnsFiles(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	write(t, r.project.Path, "mine.txt", "user file")
	r.next = func(AgentSetup) *fakeAgent { return &fakeAgent{stream: writes(r.project.Path, "a.go", "x")} }
	if _, err := r.turn(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	turns, _ := r.db.CodeTurns(ctx, r.task.ID)
	if _, err := r.e.Undo(ctx, turns[0].ID, []string{"a.go", "mine.txt"}); err == nil {
		t.Fatal("undo accepted a file the turn didn't change")
	}
	if got := read(t, r.project.Path, "mine.txt"); got != "user file" {
		t.Fatalf("mine.txt = %q", got)
	}
}

func TestAllowForTaskIgnoresTheDescription(t *testing.T) {
	r := newRig(t)
	second := make(chan sdk.RequestPermissionResponse, 1)
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			fa.ask(sdk.ToolKindExecute, `{"command":"go test ./...","description":"Run the tests","workdir":"/p"}`)
			second <- fa.ask(sdk.ToolKindExecute, `{"command":"go test ./...","description":"Run tests again after the fix","workdir":"/p"}`)
			return llm.Response{Text: "ok"}, nil
		}}
	}
	go func() { _, _ = r.turn(context.Background(), "go") }()
	a := r.waitPending()
	if err := r.e.Decide(context.Background(), a.ID, "allow_task"); err != nil {
		t.Fatal(err)
	}
	select {
	case resp := <-second:
		if resp.Outcome.Selected == nil || resp.Outcome.Selected.OptionId != "once" {
			t.Fatalf("second answer: %+v", resp.Outcome)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the same command with a new description waited for the user again")
	}
}

func TestNoEmitAfterTurnReturns(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	task, _ := r.db.GetCodeTask(ctx, r.task.ID)
	var mu sync.Mutex
	after := false
	late := 0
	if _, err := r.e.Turn(ctx, task, r.char, "go", "user", func(runner.Event) {
		mu.Lock()
		defer mu.Unlock()
		if after {
			late++
		}
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	after = true
	mu.Unlock()
	// A tool update the agent's reader goroutine delivers after the turn ended.
	r.agent(0).setup.OnUpdate(sdk.SessionNotification{Update: sdk.SessionUpdate{ToolCall: &sdk.SessionUpdateToolCall{ToolCallId: "late", Title: "x"}}})
	mu.Lock()
	defer mu.Unlock()
	if late != 0 {
		t.Fatalf("%d events written after the turn returned", late)
	}
}

func TestTurnEmitterDropsAfterClose(t *testing.T) {
	n := 0
	emit, closeEmit := turnEmitter(func(runner.Event) { n++ })
	grabbed := emit // what onUpdate holds while it stores the event
	emit(runner.Event{Type: "task"})
	closeEmit()
	grabbed(runner.Event{Type: "task"})
	if n != 1 {
		t.Fatalf("%d events reached the stream, want 1", n)
	}
}

func TestAutoApproveRunsCommandsWithoutAsking(t *testing.T) {
	r := newRig(t)
	if err := r.db.SetProjectAuto(context.Background(), r.project.ID, true); err != nil {
		t.Fatal(err)
	}
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			fa.ask(sdk.ToolKindExecute, `{"command":"go test ./..."}`)
			return llm.Response{Text: "ok"}, nil
		}}
	}
	if _, err := r.turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if ans := r.agent(0).answers; len(ans) != 1 || ans[0].Outcome.Selected == nil || ans[0].Outcome.Selected.OptionId != "once" {
		t.Fatalf("answers: %+v", ans)
	}
	if list, _ := r.db.PendingCodeApprovals(context.Background(), r.task.ID); len(list) != 0 {
		t.Fatalf("auto mode stored an approval: %+v", list)
	}
}

func TestSwitchingAgentStartsFreshSession(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.db.SetCodeTaskSession(ctx, r.task.ID, "s1", "opencode", "m"); err != nil {
		t.Fatal(err)
	}
	r.char.Provider = "claude"
	events, err := r.turn(ctx, "go on")
	if err != nil {
		t.Fatal(err)
	}
	if s := r.agent(0).setup; s.SessionID != "" || s.Seed == "" {
		t.Fatalf("setup: session %q seed %q", s.SessionID, s.Seed)
	}
	var notice string
	for _, ev := range events {
		var d struct {
			Kind    string `json:"kind"`
			Payload struct {
				Text string `json:"text"`
			} `json:"payload"`
		}
		if ev.Type == "task" && json.Unmarshal(ev.Data, &d) == nil && d.Kind == "notice" {
			notice = d.Payload.Text
		}
	}
	if !strings.HasPrefix(notice, "Switched to Claude") {
		t.Fatalf("notice: %q", notice)
	}
}

func TestSameAgentResumes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.db.SetCodeTaskSession(ctx, r.task.ID, "s1", "opencode", "m"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.turn(ctx, "go on"); err != nil {
		t.Fatal(err)
	}
	if s := r.agent(0).setup; s.SessionID != "s1" {
		t.Fatalf("session %q, want s1", s.SessionID)
	}
}

func TestSwitchingAgentReplacesLiveAgent(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.turn(ctx, "start"); err != nil {
		t.Fatal(err)
	}
	r.char.Provider = "claude"
	if _, err := r.turn(ctx, "go on"); err != nil {
		t.Fatal(err)
	}
	if _, closed := r.agent(0).counts(); closed != 1 {
		t.Fatalf("the OpenCode agent was not stopped: closed %d", closed)
	}
	if s := r.agent(1).setup; s.SessionID != "" || s.Seed == "" {
		t.Fatalf("setup: session %q seed %q", s.SessionID, s.Seed)
	}
}

// The card reads Running to show a turn that outlived its chat stream, and
// how long the agent has been quiet.
func TestRunningTracksActivity(t *testing.T) {
	r := newRig(t)
	var during, later time.Time
	var running bool
	r.next = func(AgentSetup) *fakeAgent {
		return &fakeAgent{stream: func(_ context.Context, fa *fakeAgent, _ llm.Request) (llm.Response, error) {
			during, running = r.e.Running(r.task.ID)
			time.Sleep(5 * time.Millisecond)
			fa.setup.OnUpdate(sdk.SessionNotification{Update: sdk.SessionUpdate{ToolCall: &sdk.SessionUpdateToolCall{
				ToolCallId: "t1", Title: "ls", Kind: sdk.ToolKindExecute, Status: sdk.ToolCallStatusPending,
			}}})
			later, _ = r.e.Running(r.task.ID)
			return llm.Response{Text: "ok"}, nil
		}}
	}
	if _, running := r.e.Running(r.task.ID); running {
		t.Fatal("running before any turn")
	}
	if _, err := r.turn(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if !running || during.IsZero() {
		t.Fatalf("during the turn: running %v at %v", running, during)
	}
	if !later.After(during) {
		t.Fatalf("a tool call didn't count as activity: %v then %v", during, later)
	}
	if _, running := r.e.Running(r.task.ID); running {
		t.Fatal("still running after the turn")
	}
}

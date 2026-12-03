package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
)

// onceOptions are OpenCode's permission choices, as the spike saw them.
var onceOptions = []sdk.PermissionOption{
	{OptionId: "once", Name: "Allow once", Kind: sdk.PermissionOptionKindAllowOnce},
	{OptionId: "always", Name: "Always allow", Kind: sdk.PermissionOptionKindAllowAlways},
	{OptionId: "reject", Name: "Reject", Kind: sdk.PermissionOptionKindRejectOnce},
}

func newTestTask(t *testing.T, a *fakeAgent, cfg TaskConfig) *TaskModel {
	t.Helper()
	tools, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tools.Close() })
	if cfg.Home == "" {
		cfg.Home = t.TempDir()
	}
	if cfg.Cwd == "" {
		cfg.Cwd = t.TempDir()
	}
	cfg.Tools = tools
	cfg.Dial = a.dialer()
	f := testFlavor(nil)
	f.mode = "squad-code"
	cfg.flavor = &f
	m, err := NewTask(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

func taskReq(msgs ...string) llm.Request {
	req := llm.Request{Model: "a", System: "You are Dev.", Tools: echoSpec()}
	for _, m := range msgs {
		req.Messages = append(req.Messages, llm.Message{Role: "user", Content: m})
	}
	return req
}

func promptText(p sdk.PromptRequest) string {
	var b strings.Builder
	for _, c := range p.Prompt {
		if c.Text != nil {
			b.WriteString(c.Text.Text)
		}
	}
	return b.String()
}

func endTurn(context.Context, *fakeAgent, sdk.PromptRequest) (sdk.PromptResponse, error) {
	return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
}

func TestTaskOpenNewSessionAndMode(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	cwd := t.TempDir()
	m := newTestTask(t, a, TaskConfig{Cwd: cwd})
	if err := m.Open(context.Background(), echoSpec()); err != nil {
		t.Fatal(err)
	}
	news := a.newSessions()
	if len(news) != 1 || news[0].Cwd != cwd {
		t.Fatalf("session/new: %+v", news)
	}
	var mode string
	for _, c := range a.configCalls() {
		if c.ValueId != nil && c.ValueId.ConfigId == "mode" {
			mode = string(c.ValueId.Value)
		}
	}
	if mode != "squad-code" {
		t.Fatalf("mode = %q, want squad-code", mode)
	}
	if m.SessionID() == "" {
		t.Fatal("no session id")
	}
}

func TestTaskResumesStoredSession(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	cwd := t.TempDir()
	m := newTestTask(t, a, TaskConfig{Cwd: cwd, SessionID: "ses_1"})
	if err := m.Open(context.Background(), echoSpec()); err != nil {
		t.Fatal(err)
	}
	res := a.resumesSeen()
	if len(res) != 1 || res[0].SessionId != "ses_1" || res[0].Cwd != cwd {
		t.Fatalf("session/resume: %+v", res)
	}
	if n := len(a.newSessions()); n != 0 {
		t.Fatalf("%d session/new calls, want 0", n)
	}
	if m.SessionID() != "ses_1" {
		t.Fatalf("session id %q", m.SessionID())
	}
}

func TestTaskResumeFailure(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.resumeErr = errors.New("no such session")
	m := newTestTask(t, a, TaskConfig{SessionID: "ses_gone"})
	err := m.Open(context.Background(), echoSpec())
	if !errors.Is(err, ErrResumeFailed) {
		t.Fatalf("open: %v, want ErrResumeFailed", err)
	}
	if n := len(a.promptsSeen()); n != 0 {
		t.Fatalf("%d prompts sent", n)
	}
}

func TestTaskSecondTurnSendsOnlyNewMessage(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = endTurn
	m := newTestTask(t, a, TaskConfig{})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("fix the login"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("fix the login", "also add a test"), nil); err != nil {
		t.Fatal(err)
	}
	p := a.promptsSeen()
	if len(p) != 2 {
		t.Fatalf("%d prompts", len(p))
	}
	if !strings.Contains(promptText(p[0]), "fix the login") {
		t.Fatalf("first prompt: %q", promptText(p[0]))
	}
	if got := promptText(p[1]); got != "also add a test" {
		t.Fatalf("second prompt = %q, want only the new message", got)
	}
}

func TestTaskResumedSessionSendsOnlyNewMessage(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = endTurn
	m := newTestTask(t, a, TaskConfig{SessionID: "ses_1"})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("old", "next step"), nil); err != nil {
		t.Fatal(err)
	}
	if got := promptText(a.promptsSeen()[0]); got != "next step" {
		t.Fatalf("prompt after resume = %q", got)
	}
}

func TestTaskKeepsSessionBetweenTurns(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = endTurn
	m := newTestTask(t, a, TaskConfig{})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(a.closeIDs()); n != 0 {
		t.Fatalf("%d session/close calls", n)
	}
	if n := len(a.newSessions()); n != 1 {
		t.Fatalf("%d session/new calls", n)
	}
}

func TestTaskToolCallReachesCurrentTurn(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		a.toolCall(req.SessionId, "echo")
		if _, _, err := a.callMCP(ctx, url, token, "echo", map[string]any{}); err != nil {
			return sdk.PromptResponse{}, err
		}
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestTask(t, a, TaskConfig{})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	for turn := 1; turn <= 2; turn++ {
		var got string
		req := taskReq("go")
		req.Exec = func(_ context.Context, _ string, call llm.ToolCall) (string, error) {
			got = call.Name
			return "ok", nil
		}
		if _, err := m.Stream(ctx, req, nil); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if got != "echo" {
			t.Fatalf("turn %d: Exec saw %q", turn, got)
		}
	}
}

func TestTaskPermitDecides(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	var answer sdk.RequestPermissionResponse
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		var err error
		answer, err = a.askWith(req.SessionId, sdk.ToolCallUpdate{Title: sdk.PatchSet("ls")}, onceOptions)
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, err
	}
	m := newTestTask(t, a, TaskConfig{Permit: func(_ context.Context, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse {
		return AllowOnce(req)
	}})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
		t.Fatal(err)
	}
	if answer.Outcome.Selected == nil || answer.Outcome.Selected.OptionId != "once" {
		t.Fatalf("answer: %+v", answer.Outcome)
	}
}

func TestTaskNeverAlways(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	var answer sdk.RequestPermissionResponse
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		var err error
		answer, err = a.askWith(req.SessionId, sdk.ToolCallUpdate{Title: sdk.PatchSet("ls")}, onceOptions)
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, err
	}
	m := newTestTask(t, a, TaskConfig{Permit: func(_ context.Context, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse {
		return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{
			Selected: &sdk.RequestPermissionOutcomeSelected{OptionId: "always", Outcome: "selected"}}}
	}})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
		t.Fatal(err)
	}
	if answer.Outcome.Selected == nil || answer.Outcome.Selected.OptionId != "reject" {
		t.Fatalf("answer: %+v, want reject", answer.Outcome)
	}
}

func TestTaskPermitOutlastsIdle(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		_, err := a.askWith(req.SessionId, sdk.ToolCallUpdate{Title: sdk.PatchSet("ls")}, onceOptions)
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, err
	}
	m := newTestTask(t, a, TaskConfig{IdleTimeout: 50 * time.Millisecond,
		Permit: func(_ context.Context, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse {
			time.Sleep(200 * time.Millisecond) // the user reading the request
			return AllowOnce(req)
		}})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
		t.Fatalf("turn ended with %v while waiting for the user", err)
	}
}

func TestTaskForwardsUpdates(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		a.send(req.SessionId, sdk.SessionUpdate{ToolCall: &sdk.SessionUpdateToolCall{ToolCallId: "t1", Title: "write", Kind: sdk.ToolKindEdit}})
		a.send(req.SessionId, sdk.SessionUpdate{ToolCallUpdate: &sdk.SessionToolCallUpdate{ToolCallId: "t1", Status: sdk.PatchSet(sdk.ToolCallStatusCompleted)}})
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	var mu sync.Mutex
	var seen []string
	m := newTestTask(t, a, TaskConfig{OnUpdate: func(n sdk.SessionNotification) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case n.Update.ToolCall != nil:
			seen = append(seen, "tool_call")
		case n.Update.ToolCallUpdate != nil:
			seen = append(seen, "tool_call_update")
		}
	}})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, ",") != "tool_call,tool_call_update" {
		t.Fatalf("updates: %v", seen)
	}
}

func TestTaskWritesNothingIntoHome(t *testing.T) {
	build := map[string]func(*testing.T, *fakeAgent, TaskConfig) *TaskModel{
		"opencode": newTestTask,
		"claude":   newClaudeTask,
	}
	for agent, newTask := range build {
		t.Run(agent, func(t *testing.T) {
			a := newFakeAgent(sdk.McpCapabilities{Http: true})
			a.configOptions = modelOptions("a")
			home := t.TempDir()
			m := newTask(t, a, TaskConfig{Home: home})
			ctx := context.Background()
			if err := m.Open(ctx, echoSpec()); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
				t.Fatal(err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(home)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("a task start wrote into the user's home: %v", entries)
			}
		})
	}
}

func TestOpenCodeTaskSignInHint(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.authRequired = true
	tools, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tools.Close() })
	m, err := NewTask(TaskConfig{Agent: "opencode", Home: t.TempDir(), Cwd: t.TempDir(), Tools: tools, Dial: a.dialer()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	err = m.Open(context.Background(), echoSpec())
	if err == nil || !strings.Contains(err.Error(), "opencode auth login (pick OpenCode Go)") {
		t.Fatalf("open: %v", err)
	}
	if strings.Contains(err.Error(), "HOME=") {
		t.Fatalf("sign-in hint sets a home: %v", err)
	}
}

func TestCodeConfigEnvAgent(t *testing.T) {
	var raw string
	for _, kv := range CodeConfigEnv() {
		if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok {
			raw = v
		}
	}
	if raw == "" {
		t.Fatal("CodeConfigEnv carries no OPENCODE_CONFIG_CONTENT")
	}
	var cfg struct {
		Agent map[string]struct {
			Permission map[string]string `json:"permission"`
			Tools      map[string]bool   `json:"tools"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	code, ok := cfg.Agent["squad-code"]
	if !ok {
		t.Fatalf("no squad-code agent: %s", raw)
	}
	want := map[string]string{"edit": "allow", "bash": "ask", "webfetch": "deny", "external_directory": "deny"}
	for k, v := range want {
		if code.Permission[k] != v {
			t.Fatalf("permission %s = %q, want %q", k, code.Permission[k], v)
		}
	}
	if code.Tools["websearch"] || code.Tools["webfetch"] {
		t.Fatalf("web tools on: %v", code.Tools)
	}
}

func TestTaskSeedInFirstPrompt(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = endTurn
	m := newTestTask(t, a, TaskConfig{Seed: "Goal: fix the login"})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := m.Stream(ctx, taskReq("go on"), nil); err != nil {
			t.Fatal(err)
		}
	}
	p := a.promptsSeen()
	if !strings.HasPrefix(promptText(p[0]), "Goal: fix the login") {
		t.Fatalf("first prompt: %q", promptText(p[0]))
	}
	if strings.Contains(promptText(p[1]), "Goal:") {
		t.Fatalf("seed repeated: %q", promptText(p[1]))
	}
}

func TestTaskExitedAfterCrash(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	m := newTestTask(t, a, TaskConfig{})
	if err := m.Open(context.Background(), echoSpec()); err != nil {
		t.Fatal(err)
	}
	if m.Exited() {
		t.Fatal("exited before the crash")
	}
	a.crash()
	deadline := time.Now().Add(5 * time.Second)
	for !m.Exited() {
		if time.Now().After(deadline) {
			t.Fatal("Exited never reported the crash")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTaskQuietCommandOutlastsIdle(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		a.send(req.SessionId, sdk.SessionUpdate{ToolCall: &sdk.SessionUpdateToolCall{
			ToolCallId: "t1", Title: "go test ./...", Kind: sdk.ToolKindExecute, Status: sdk.ToolCallStatusInProgress}})
		time.Sleep(200 * time.Millisecond) // a build that prints nothing
		a.send(req.SessionId, sdk.SessionUpdate{ToolCallUpdate: &sdk.SessionToolCallUpdate{
			ToolCallId: "t1", Status: sdk.PatchSet(sdk.ToolCallStatusCompleted)}})
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestTask(t, a, TaskConfig{IdleTimeout: 50 * time.Millisecond})
	ctx := context.Background()
	if err := m.Open(ctx, echoSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stream(ctx, taskReq("go"), nil); err != nil {
		t.Fatalf("turn ended with %v during a quiet command", err)
	}
}

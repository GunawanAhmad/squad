package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
)

// modelOptions is a session's "model" picker with these values.
func modelOptions(values ...string) []sdk.SessionConfigOption {
	opts := make(sdk.SessionConfigSelectOptionsUngrouped, 0, len(values))
	for _, v := range values {
		opts = append(opts, sdk.SessionConfigSelectOption{Name: v, Value: sdk.SessionConfigValueId(v)})
	}
	return []sdk.SessionConfigOption{{Select: &sdk.SessionConfigOptionSelect{
		Id: "model", Name: "Model", CurrentValue: sdk.SessionConfigValueId(values[0]),
		Type: "select", Options: sdk.SessionConfigSelectOptions{Ungrouped: &opts},
	}}}
}

// echoSpec is the app tool the fake agent calls through MCP.
func echoSpec() []llm.ToolSpec {
	return []llm.ToolSpec{{
		Name: "echo", Description: "echo the arguments",
		Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
	}}
}

// cleanupLog records the per-turn transcript deletion.
type cleanupLog struct {
	mu   sync.Mutex
	home []string
	cwd  []string
	ids  []sdk.SessionId
}

func (c *cleanupLog) cleanup(home, cwd string, id sdk.SessionId) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.home = append(c.home, home)
	c.cwd = append(c.cwd, cwd)
	c.ids = append(c.ids, id)
	return nil
}

func (c *cleanupLog) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.ids)
}

// testFlavor is an agent without its own quirks: the persona is an override,
// the history is the plain transcript, and the model id is the character's.
func testFlavor(cleanup func(home, cwd string, id sdk.SessionId) error) flavor {
	return flavor{
		name:    "test",
		missing: "install it",
		newSession: func(cwd, system string, mcp []sdk.McpServer) sdk.NewSessionRequest {
			return sdk.NewSessionRequest{
				Cwd:        cwd,
				McpServers: mcp,
				SystemPrompt: &sdk.SystemPrompt{
					Mode:    sdk.SystemPromptModeOverride,
					Content: []sdk.ContentBlock{{Text: &sdk.ContentBlockText{Type: "text", Text: system}}},
				},
			}
		},
		prompt: func(_, transcript string) []sdk.ContentBlock {
			return []sdk.ContentBlock{{Text: &sdk.ContentBlockText{Type: "text", Text: transcript}}}
		},
		modelID:  func(model string) string { return model },
		pickerID: func(value string) string { return value },
		usage: func(resp sdk.PromptResponse) llm.Usage {
			if resp.Usage == nil {
				return llm.Usage{}
			}
			return llm.Usage{InputTokens: int(resp.Usage.InputTokens), OutputTokens: int(resp.Usage.OutputTokens)}
		},
		cleanup: cleanup,
	}
}

func newTestModel(t *testing.T, a *fakeAgent, cfg Config) *Model {
	t.Helper()
	tools, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tools.Close() })
	if cfg.Home == "" {
		cfg.Home = t.TempDir()
	}
	cfg.Tools = tools
	cfg.Dial = a.dialer()
	m := newModel(testFlavor(nil), cfg)
	t.Cleanup(func() { m.Close() })
	return m
}

// chunks collects onText calls from the ACP reader goroutine.
type chunks struct {
	mu   sync.Mutex
	text []string
}

func (c *chunks) add(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text = append(c.text, s)
}

func (c *chunks) joined() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.text, "")
}

func TestStreamText(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		a.say(req.SessionId, "Hel")
		a.say(req.SessionId, "lo")
		return sdk.PromptResponse{
			StopReason: sdk.StopReasonEndTurn,
			Usage:      &sdk.Usage{InputTokens: 7, OutputTokens: 2},
		}, nil
	}
	log := &cleanupLog{}
	m := newTestModel(t, a, Config{})
	m.f = testFlavor(log.cleanup)

	var got chunks
	res, err := m.Stream(context.Background(), llm.Request{
		Model: "a", System: "SYS", CharacterID: "ria",
		Messages: []llm.Message{{Role: "user", Content: "hi"}},
	}, got.add)
	if err != nil {
		t.Fatal(err)
	}
	if got.joined() != "Hello" || res.Text != "Hello" {
		t.Fatalf("onText %q, Text %q", got.joined(), res.Text)
	}
	if res.Usage.InputTokens != 7 || res.Usage.OutputTokens != 2 {
		t.Fatalf("usage: %+v", res.Usage)
	}
	if len(a.closeIDs()) != 1 {
		t.Fatalf("session/close calls = %v, want 1", a.closeIDs())
	}
	if log.count() != 1 {
		t.Fatalf("cleanup calls = %d, want 1", log.count())
	}
	news := a.newSessions()
	if len(news) != 1 || news[0].Cwd == "" || !strings.HasSuffix(news[0].Cwd, "/work/ria") {
		t.Fatalf("session cwd: %+v", news)
	}
	sp := news[0].SystemPrompt
	if sp == nil || sp.Mode != sdk.SystemPromptModeOverride || sp.Content[0].Text.Text != "SYS" {
		t.Fatalf("system prompt: %+v", sp)
	}
	if reqs := a.configCalls(); len(reqs) != 1 || reqs[0].ValueId.Value != "a" {
		t.Fatalf("config calls: %+v", reqs)
	}
	prompt := a.promptsSeen()[0]
	if text := prompt.Prompt[0].Text.Text; text != "hi" {
		t.Fatalf("prompt: %q", text)
	}
}

func TestStreamDropsThoughts(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		a.think(req.SessionId, "hmm, should I?")
		a.say(req.SessionId, "Hi.")
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestModel(t, a, Config{})
	var got chunks
	res, err := m.Stream(context.Background(), llm.Request{Model: "a"}, got.add)
	if err != nil {
		t.Fatal(err)
	}
	if got.joined() != "Hi." || res.Text != "Hi." {
		t.Fatalf("text = %q / %q, want only the message", got.joined(), res.Text)
	}
}

func TestStreamToolCall(t *testing.T) {
	cases := []struct {
		name string
		// toolCallFirst scripts the ACP update before the MCP call, which is
		// the usual order. The other case tests the opposite order.
		toolCallFirst bool
	}{
		{name: "the update arrives first", toolCallFirst: true},
		{name: "the MCP call arrives first", toolCallFirst: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newFakeAgent(sdk.McpCapabilities{Http: true})
			a.configOptions = modelOptions("a")
			a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
				url, token := a.mcpFor(req.SessionId)
				a.say(req.SessionId, "Looking. ")
				if tc.toolCallFirst {
					a.toolCall(req.SessionId, "mcp__squad__echo")
				} else {
					go func() {
						time.Sleep(100 * time.Millisecond)
						a.toolCall(req.SessionId, "mcp__squad__echo")
					}()
				}
				if _, _, err := a.callMCP(ctx, url, token, "echo", map[string]any{"q": 1}); err != nil {
					return sdk.PromptResponse{}, err
				}
				a.say(req.SessionId, "Done.")
				return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
			}
			m := newTestModel(t, a, Config{})

			var preambles []string
			var got chunks
			res, err := m.Stream(context.Background(), llm.Request{
				Model: "a", Tools: echoSpec(),
				Exec: func(_ context.Context, preamble string, call llm.ToolCall) (string, error) {
					preambles = append(preambles, preamble)
					if call.Name != "echo" || call.Arguments != `{"q":1}` {
						t.Errorf("exec call: %+v", call)
					}
					return "ok", nil
				},
			}, got.add)
			if err != nil {
				t.Fatal(err)
			}
			if len(preambles) != 1 || preambles[0] != "Looking. " {
				t.Fatalf("preambles = %q, want the text before the call", preambles)
			}
			if res.Text != "Done." || got.joined() != "Looking. Done." {
				t.Fatalf("Text = %q, streamed %q", res.Text, got.joined())
			}
		})
	}
}

func TestStreamToolError(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	var toolText string
	var toolIsError bool
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		a.toolCall(req.SessionId, "mcp__squad__echo")
		text, isError, err := a.callMCP(ctx, url, token, "echo", map[string]any{"q": "boom"})
		if err != nil {
			return sdk.PromptResponse{}, err
		}
		toolText, toolIsError = text, isError
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestModel(t, a, Config{})
	_, err := m.Stream(context.Background(), llm.Request{
		Model: "a", Tools: echoSpec(),
		Exec: func(context.Context, string, llm.ToolCall) (string, error) {
			return "error: boom", errors.New("boom")
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !toolIsError || toolText != "error: boom" {
		t.Fatalf("agent saw (%q, %v), want the error result", toolText, toolIsError)
	}
}

func TestStreamStepLimit(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		a.say(req.SessionId, "Working. ")
		a.toolCall(req.SessionId, "mcp__squad__echo")
		_, _, _ = a.callMCP(ctx, url, token, "echo", map[string]any{})
		select {
		case <-a.cancelled:
			return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
		default:
			return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
		}
	}
	m := newTestModel(t, a, Config{})
	var got chunks
	res, err := m.Stream(context.Background(), llm.Request{
		Model: "a", Tools: echoSpec(),
		Exec: func(context.Context, string, llm.ToolCall) (string, error) {
			return "error: stopped: too many tool steps", fmt.Errorf("%w", llm.ErrStepLimit)
		},
	}, got.add)
	if err != nil {
		t.Fatalf("step limit must not fail the turn: %v", err)
	}
	// Only the text after the last call is the reply; the runner stored the
	// preamble with the stub.
	if res.Text != "" || got.joined() != "Working. " {
		t.Fatalf("Text = %q, streamed %q", res.Text, got.joined())
	}
	if len(a.cancelIDs()) != 1 {
		t.Fatalf("cancel sent %d times, want once", len(a.cancelIDs()))
	}
}

func TestStreamStopReasons(t *testing.T) {
	for _, reason := range []sdk.StopReason{
		sdk.StopReasonMaxTokens, sdk.StopReasonMaxTurnRequests, sdk.StopReasonRefusal,
	} {
		t.Run(string(reason), func(t *testing.T) {
			a := newFakeAgent(sdk.McpCapabilities{Http: true})
			a.configOptions = modelOptions("a")
			a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
				a.say(req.SessionId, "partial")
				return sdk.PromptResponse{StopReason: reason}, nil
			}
			m := newTestModel(t, a, Config{})
			res, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
			if err == nil || !strings.Contains(err.Error(), string(reason)) {
				t.Fatalf("err = %v, want the stop reason named", err)
			}
			if res.Text != "partial" {
				t.Fatalf("Text = %q, want the partial reply", res.Text)
			}
		})
	}
}

func TestStreamIdleTimeout(t *testing.T) {
	t.Run("a silent agent times out", func(t *testing.T) {
		a := newFakeAgent(sdk.McpCapabilities{Http: true})
		a.configOptions = modelOptions("a")
		a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
			<-a.cancelled // go silent until the client gives up
			return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
		}
		m := newTestModel(t, a, Config{IdleTimeout: 50 * time.Millisecond})
		_, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
		if err == nil || !strings.Contains(err.Error(), "timed out (idle)") {
			t.Fatalf("err = %v, want the idle timeout", err)
		}
		if len(a.cancelIDs()) != 1 {
			t.Fatalf("cancel sent %d times, want once", len(a.cancelIDs()))
		}
	})

	t.Run("the agent's own last error is named", func(t *testing.T) {
		a := newFakeAgent(sdk.McpCapabilities{Http: true})
		a.configOptions = modelOptions("a")
		a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
			<-a.cancelled
			return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
		}
		m := newTestModel(t, a, Config{IdleTimeout: 50 * time.Millisecond})
		m.f.lastError = func(_ string, id sdk.SessionId) string {
			if id == "" {
				return ""
			}
			return "Free usage limit reached"
		}
		_, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
		if err == nil || err.Error() != "test agent timed out (idle); last error: Free usage limit reached" {
			t.Fatalf("err = %v, want the idle timeout with the agent's error", err)
		}
	})

	t.Run("a slow tool pauses the idle timer", func(t *testing.T) {
		a := newFakeAgent(sdk.McpCapabilities{Http: true})
		a.configOptions = modelOptions("a")
		a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
			url, token := a.mcpFor(req.SessionId)
			a.toolCall(req.SessionId, "mcp__squad__echo")
			if _, _, err := a.callMCP(ctx, url, token, "echo", map[string]any{}); err != nil {
				return sdk.PromptResponse{}, err
			}
			return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
		}
		m := newTestModel(t, a, Config{IdleTimeout: 40 * time.Millisecond})
		_, err := m.Stream(context.Background(), llm.Request{
			Model: "a", Tools: echoSpec(),
			Exec: func(context.Context, string, llm.ToolCall) (string, error) {
				time.Sleep(120 * time.Millisecond)
				return "ok", nil
			},
		}, nil)
		if err != nil {
			t.Fatalf("a tool that outlasts the idle timeout failed the turn: %v", err)
		}
	})
}

func TestStreamContextCancel(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var toolURL, toolToken string
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		toolURL, toolToken = url, token
		a.toolCall(req.SessionId, "mcp__squad__echo")
		_, _, _ = a.callMCP(ctx, url, token, "echo", map[string]any{})
		return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
	}
	m := newTestModel(t, a, Config{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.Stream(ctx, llm.Request{
			Model: "a", Tools: echoSpec(),
			Exec: func(context.Context, string, llm.ToolCall) (string, error) {
				started <- struct{}{}
				<-release
				return "ok", nil
			},
		}, nil)
		done <- err
	}()
	<-started
	cancel()
	// Give the adapter a moment to send session/cancel, then let the tool end.
	close(release)

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if ids := a.cancelIDs(); len(ids) != 1 {
		t.Fatalf("cancel sent %d times, want once", len(ids))
	}
	if ids := a.closeIDs(); len(ids) != 1 {
		t.Fatalf("close sent %d times, want once after a cancel", len(ids))
	}
	if _, _, err := a.callMCP(context.Background(), toolURL, toolToken, "echo", map[string]any{}); err == nil {
		t.Fatal("the turn's token still works after the turn")
	}
}

func TestStreamAuthRequired(t *testing.T) {
	t.Run("session/new", func(t *testing.T) {
		a := newFakeAgent(sdk.McpCapabilities{Http: true})
		a.authRequired = true
		a.configOptions = modelOptions("a")
		m := newTestModel(t, a, Config{})
		_, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
		if err == nil || !strings.Contains(err.Error(), "not signed in") || !strings.Contains(err.Error(), "install it") {
			t.Fatalf("err = %v, want the sign-in instruction", err)
		}
	})

	t.Run("session/prompt", func(t *testing.T) {
		// Claude Code answers session/new, then refuses the prompt.
		a := newFakeAgent(sdk.McpCapabilities{Http: true})
		a.configOptions = modelOptions("a")
		a.onPrompt = func(context.Context, *fakeAgent, sdk.PromptRequest) (sdk.PromptResponse, error) {
			return sdk.PromptResponse{}, sdk.NewAuthRequired(nil)
		}
		m := newTestModel(t, a, Config{})
		_, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
		if err == nil || !strings.Contains(err.Error(), "not signed in") || !strings.Contains(err.Error(), "install it") {
			t.Fatalf("err = %v, want the sign-in instruction", err)
		}
	})
}

func TestStreamUnknownModel(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a", "b")
	m := newTestModel(t, a, Config{})
	_, err := m.Stream(context.Background(), llm.Request{Model: "c"}, nil)
	if err == nil || !strings.Contains(err.Error(), `no model "c"`) {
		t.Fatalf("err = %v, want the missing model named", err)
	}
	if got := len(a.promptsSeen()); got != 0 {
		t.Fatalf("prompt sent %d times, want none", got)
	}
}

func TestStreamProcessExit(t *testing.T) {
	var mu sync.Mutex
	prompts := 0
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		mu.Lock()
		prompts++
		first := prompts == 1
		mu.Unlock()
		if first {
			a.crash()
			time.Sleep(200 * time.Millisecond) // the client must notice the exit
			return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
		}
		a.say(req.SessionId, "back")
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestModel(t, a, Config{})
	_, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
	if err == nil || !strings.Contains(err.Error(), "agent exited") {
		t.Fatalf("err = %v, want the agent's exit", err)
	}

	res, err := m.Stream(context.Background(), llm.Request{Model: "a"}, nil)
	if err != nil {
		t.Fatalf("the turn after an exit: %v", err)
	}
	if res.Text != "back" {
		t.Fatalf("Text = %q", res.Text)
	}
	if got := a.dialCount(); got != 2 {
		t.Fatalf("dials = %d, want a new process", got)
	}
}

func TestStreamConcurrentSessions(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		a.say(req.SessionId, "text for "+string(req.SessionId))
		time.Sleep(20 * time.Millisecond)
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestModel(t, a, Config{})

	type result struct {
		text string
		err  error
	}
	run := func(system string) result {
		var got chunks
		_, err := m.Stream(context.Background(), llm.Request{Model: "a", System: system}, got.add)
		return result{text: got.joined(), err: err}
	}
	results := make(chan result, 2)
	go func() { results <- run("A") }()
	go func() { results <- run("B") }()
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		seen[r.text] = true
	}
	if len(seen) != 2 {
		t.Fatalf("both turns got the same text: %v", seen)
	}
	for text := range seen {
		if text != "text for s1" && text != "text for s2" {
			t.Fatalf("unexpected session text %q", text)
		}
	}
}

// The agent connection delivers every session's notifications on one
// goroutine. A tool that is running must not hold that goroutine: one chat's
// fetch_url would otherwise stall a room's reply.
func TestStreamBlockedToolDoesNotStallOtherTurns(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var prompts atomic.Int32
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		if prompts.Add(1) == 1 {
			url, token := a.mcpFor(req.SessionId)
			a.toolCall(req.SessionId, "mcp__squad__echo")
			go func() {
				// A second tool_call while the first tool still runs. Before
				// the seenMu split this update, and with it every other
				// session's reply, waited for Exec.
				time.Sleep(100 * time.Millisecond)
				a.toolCall(req.SessionId, "mcp__squad__echo")
			}()
			_, _, err := a.callMCP(ctx, url, token, "echo", map[string]any{})
			return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, err
		}
		a.say(req.SessionId, "B is fine")
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	m := newTestModel(t, a, Config{})

	doneA := make(chan error, 1)
	go func() {
		_, err := m.Stream(context.Background(), llm.Request{
			Model: "a", Tools: echoSpec(),
			Exec: func(context.Context, string, llm.ToolCall) (string, error) {
				started <- struct{}{}
				<-release
				return "ok", nil
			},
		}, nil)
		doneA <- err
	}()
	<-started
	// Let the second tool_call reach the connection and wait behind the tool.
	time.Sleep(150 * time.Millisecond)

	var got chunks
	doneB := make(chan error, 1)
	go func() {
		_, err := m.Stream(context.Background(), llm.Request{Model: "a"}, got.add)
		doneB <- err
	}()
	select {
	case err := <-doneB:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("one turn's running tool stalled another turn")
	}
	if got.joined() != "B is fine" {
		t.Fatalf("B text = %q", got.joined())
	}

	close(release)
	if err := <-doneA; err != nil {
		t.Fatal(err)
	}
}

// The turn timer is the only guard while a tool runs (the idle timer pauses).
func TestStreamTurnTimeoutDuringTool(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		a.toolCall(req.SessionId, "mcp__squad__echo")
		_, _, _ = a.callMCP(ctx, url, token, "echo", map[string]any{})
		select {
		case <-a.cancelled:
			return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
		default:
			return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
		}
	}
	m := newTestModel(t, a, Config{TurnTimeout: 50 * time.Millisecond, IdleTimeout: time.Hour})

	var finished atomic.Bool
	start := time.Now()
	_, err := m.Stream(context.Background(), llm.Request{
		Model: "a", Tools: echoSpec(),
		Exec: func(context.Context, string, llm.ToolCall) (string, error) {
			time.Sleep(200 * time.Millisecond)
			finished.Store(true)
			return "ok", nil
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out (turn)") {
		t.Fatalf("err = %v, want the turn timeout", err)
	}
	if ids := a.cancelIDs(); len(ids) != 1 {
		t.Fatalf("cancel sent %d times, want once", len(ids))
	}
	// A tool already running finishes its row; Stream must not return with it
	// still writing.
	if !finished.Load() || time.Since(start) < 200*time.Millisecond {
		t.Fatal("Stream returned while its tool was still running")
	}
}

// A call that only reaches the MCP server after Stop must not run: its row
// would land after the turn, and its failed store write would flip a cancelled
// run to error.
func TestStreamNoToolCallAfterStop(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		<-a.cancelled // the user pressed Stop
		// The agent ignores the cancel and calls one more tool.
		_, _, _ = a.callMCP(context.Background(), url, token, "echo", map[string]any{})
		return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
	}
	m := newTestModel(t, a, Config{})

	var execs atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := m.Stream(ctx, llm.Request{
			Model: "a", Tools: echoSpec(),
			Exec: func(context.Context, string, llm.ToolCall) (string, error) {
				execs.Add(1)
				return "ok", nil
			},
		}, nil)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := execs.Load(); got != 0 {
		t.Fatalf("Exec ran %d times after the turn stopped", got)
	}
}

// A parallel call that was already waiting behind a running tool when the turn
// timed out must not run either: it is refused once it gets the mutex.
func TestStreamQueuedToolCallRefusedAfterTimeout(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	type callResult struct {
		text    string
		isError bool
		err     error
	}
	second := make(chan callResult, 1)
	queued := make(chan struct{})
	a.onPrompt = func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		url, token := a.mcpFor(req.SessionId)
		a.toolCall(req.SessionId, "mcp__squad__echo")
		go func() {
			// Before the turn timeout, so it passes the first stopped() check
			// and then queues on the mutex behind the first call.
			time.Sleep(10 * time.Millisecond)
			a.toolCall(req.SessionId, "mcp__squad__echo")
			text, isErr, err := a.callMCP(context.Background(), url, token, "echo", map[string]any{})
			second <- callResult{text, isErr, err}
			close(queued)
		}()
		_, _, _ = a.callMCP(ctx, url, token, "echo", map[string]any{})
		<-queued
		return sdk.PromptResponse{StopReason: sdk.StopReasonCancelled}, nil
	}
	m := newTestModel(t, a, Config{TurnTimeout: 50 * time.Millisecond, IdleTimeout: time.Hour})

	var execs atomic.Int32
	_, err := m.Stream(context.Background(), llm.Request{
		Model: "a", Tools: echoSpec(),
		Exec: func(context.Context, string, llm.ToolCall) (string, error) {
			execs.Add(1)
			time.Sleep(300 * time.Millisecond)
			return "ok", nil
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out (turn)") {
		t.Fatalf("err = %v, want the turn timeout", err)
	}
	if got := execs.Load(); got != 1 {
		t.Fatalf("Exec ran %d times, want only the call that was already running", got)
	}
	select {
	case res := <-second:
		if res.text != stoppedText || !res.isError {
			t.Fatalf("queued call got (%q, %v), want the stopped result", res.text, res.isError)
		}
	default:
		t.Fatal("the queued call never reached the app")
	}
}

// Once the prompt has returned, the session is only being closed: a tool call
// that arrives in that window must not run and write rows for a finished turn.
func TestStreamToolCallDuringCloseRefused(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	a.onPrompt = func(_ context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error) {
		a.say(req.SessionId, "done")
		return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
	}
	type callResult struct {
		text    string
		isError bool
		err     error
	}
	late := make(chan callResult, 1)
	a.onClose = func(id sdk.SessionId) {
		url, token := a.mcpFor(id)
		text, isErr, err := a.callMCP(context.Background(), url, token, "echo", map[string]any{})
		late <- callResult{text, isErr, err}
	}
	m := newTestModel(t, a, Config{})

	var execs atomic.Int32
	_, err := m.Stream(context.Background(), llm.Request{
		Model: "a", Tools: echoSpec(),
		Exec: func(context.Context, string, llm.ToolCall) (string, error) {
			execs.Add(1)
			return "ok", nil
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := execs.Load(); got != 0 {
		t.Fatalf("Exec ran %d times after the turn ended", got)
	}
	select {
	case res := <-late:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.text != stoppedText || !res.isError {
			t.Fatalf("late call got (%q, %v), want the stopped result", res.text, res.isError)
		}
	default:
		t.Fatal("the close-time call never reached the app")
	}
}

// ---- detection ------------------------------------------------------------

// namedModelOptions is a "model" picker whose values and labels differ.
func namedModelOptions(pairs ...[2]string) []sdk.SessionConfigOption {
	opts := make(sdk.SessionConfigSelectOptionsUngrouped, 0, len(pairs))
	for _, p := range pairs {
		opts = append(opts, sdk.SessionConfigSelectOption{Name: p[1], Value: sdk.SessionConfigValueId(p[0])})
	}
	return []sdk.SessionConfigOption{{Select: &sdk.SessionConfigOptionSelect{
		Id: "model", Name: "Model", CurrentValue: sdk.SessionConfigValueId(pairs[0][0]),
		Type: "select", Options: sdk.SessionConfigSelectOptions{Ungrouped: &opts},
	}}}
}

func TestDetectListsModels(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = namedModelOptions([2]string{"opus", "Opus"}, [2]string{"haiku", "Haiku"})
	m := newModel(claudeFlavor, Config{Home: t.TempDir(), Dial: a.dialer()})
	t.Cleanup(func() { m.Close() })

	st, models := m.Detect(context.Background())
	if st.Status != "ok" || st.Detail != "" || st.Agent != "claude" {
		t.Fatalf("status = %+v", st)
	}
	want := []ModelInfo{
		{ID: "claude/opus", Name: "Opus", Agent: "claude"},
		{ID: "claude/haiku", Name: "Haiku", Agent: "claude"},
	}
	if len(models) != len(want) {
		t.Fatalf("models = %+v", models)
	}
	for i := range want {
		if models[i] != want[i] {
			t.Fatalf("models[%d] = %+v, want %+v", i, models[i], want[i])
		}
	}
	if got := len(a.promptsSeen()); got != 0 {
		t.Fatalf("detection sent %d prompts, want none", got)
	}
	if got := a.closeIDs(); len(got) != 1 {
		t.Fatalf("session/close calls = %v, want 1", got)
	}
	news := a.newSessions()
	if len(news) != 1 || !strings.HasSuffix(news[0].Cwd, "/work/_detect") {
		t.Fatalf("session cwd: %+v", news)
	}
	if len(news[0].McpServers) != 0 {
		t.Fatalf("detection opened MCP servers: %+v", news[0].McpServers)
	}
}

func TestDetectSignedOut(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.authRequired = true
	f := testFlavor(nil)
	f.missing = "sign in here"
	m := newModel(f, Config{Home: t.TempDir(), Dial: a.dialer()})
	t.Cleanup(func() { m.Close() })

	st, models := m.Detect(context.Background())
	if st.Status != "signed_out" {
		t.Fatalf("status = %+v, want signed_out", st)
	}
	if !strings.Contains(st.Detail, "not signed in") {
		t.Fatalf("detail = %q", st.Detail)
	}
	if st.SignIn != f.missing {
		t.Fatalf("sign-in hint = %q, want %q", st.SignIn, f.missing)
	}
	if len(models) != 0 {
		t.Fatalf("models = %+v, want none", models)
	}
}

func TestDetectMissing(t *testing.T) {
	f := testFlavor(nil)
	m := newModel(f, Config{Home: t.TempDir(), Dial: func(context.Context) (*Conn, error) {
		return nil, exec.ErrNotFound
	}})
	t.Cleanup(func() { m.Close() })

	st, models := m.Detect(context.Background())
	if st.Status != "missing" || !strings.Contains(st.Detail, "not installed") {
		t.Fatalf("status = %+v", st)
	}
	if st.SignIn != f.missing {
		t.Fatalf("sign-in hint = %q", st.SignIn)
	}
	if len(models) != 0 {
		t.Fatalf("models = %+v", models)
	}
}

func TestDetectOtherError(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.newSessionErr = sdk.NewInternalError(nil)
	m := newModel(testFlavor(nil), Config{Home: t.TempDir(), Dial: a.dialer()})
	t.Cleanup(func() { m.Close() })

	st, models := m.Detect(context.Background())
	if st.Status != "error" || !strings.Contains(st.Detail, "Internal error") {
		t.Fatalf("status = %+v", st)
	}
	if len(models) != 0 {
		t.Fatalf("models = %+v", models)
	}
}

func TestStreamWithoutTools(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("a")
	m := newModel(testFlavor(nil), Config{Home: t.TempDir(), Dial: a.dialer(), Tools: nil})
	t.Cleanup(func() { m.Close() })

	if _, err := m.Stream(context.Background(), llm.Request{Model: "a"}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	news := a.newSessions()
	if len(news) != 1 {
		t.Fatalf("sessions = %d, want 1", len(news))
	}
	if len(news[0].McpServers) != 0 {
		t.Fatalf("a request with no tools opened MCP servers: %+v", news[0].McpServers)
	}
	if !strings.HasSuffix(news[0].Cwd, "/work/_jobs") {
		t.Fatalf("session cwd = %q, want the jobs folder", news[0].Cwd)
	}
}

// OpenCode offers only OpenCode Go: other providers' models are neither
// listed nor run, even when the agent is signed in to them.
func TestOpenCodeOffersOnlyGo(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	a.configOptions = modelOptions("opencode-go/a", "opencode/b-free", "openrouter/c")
	f := openCodeFlavor
	f.cleanup, f.mode = nil, ""
	m := newModel(f, Config{Home: t.TempDir(), Dial: a.dialer()})
	t.Cleanup(func() { m.Close() })

	_, models := m.Detect(context.Background())
	if len(models) != 1 || models[0].ID != "opencode-go/a" {
		t.Fatalf("models = %+v, want only opencode-go/a", models)
	}
	_, err := m.Stream(context.Background(), llm.Request{Model: "opencode/b-free"}, nil)
	if err == nil || !strings.Contains(err.Error(), `has no model "opencode/b-free"`) {
		t.Fatalf("err = %v, want the model refused", err)
	}
	if got := len(a.promptsSeen()); got != 0 {
		t.Fatalf("a refused model sent %d prompts", got)
	}
}

package acp

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdk "github.com/coder/acp-go-sdk"
)

func TestProcHandshakeAndReuse(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	p := newProc("claude", a.dialer(), "run make acp")
	ctx := context.Background()

	first, err := p.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("get returned a second connection for a live process")
	}
	if got := a.dialCount(); got != 1 {
		t.Fatalf("dials = %d, want 1", got)
	}
}

func TestProcRejectsAgentWithoutHTTPMCP(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: false})
	p := newProc("opencode", a.dialer(), "install opencode")
	_, err := p.get(context.Background())
	if err == nil || !strings.Contains(err.Error(), "does not support HTTP MCP") {
		t.Fatalf("err = %v, want a clear HTTP MCP error", err)
	}
}

func TestProcPermissionPolicy(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	p := newProc("claude", a.dialer(), "run make acp")
	if _, err := p.get(context.Background()); err != nil {
		t.Fatal(err)
	}

	res, err := a.askPermission("s1", "mcp__squad__remember")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome.Selected == nil || res.Outcome.Selected.OptionId != "allow" {
		t.Fatalf("squad tool got %+v, want the allow option", res.Outcome)
	}

	res, err = a.askPermission("s1", "Bash")
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome.Selected == nil || res.Outcome.Selected.OptionId != "reject" {
		t.Fatalf("built-in tool got %+v, want the reject option", res.Outcome)
	}
}

func TestProcRefusesFileAndTerminal(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	p := newProc("claude", a.dialer(), "run make acp")
	if _, err := p.get(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := a.readFile(context.Background(), "s1", "/etc/passwd")
	if err == nil || !strings.Contains(err.Error(), "Method not found") {
		t.Fatalf("fs/read_text_file = %v, want method not found", err)
	}
}

func TestProcRoutesBySession(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	p := newProc("claude", a.dialer(), "run make acp")
	if _, err := p.get(context.Background()); err != nil {
		t.Fatal(err)
	}
	sa, sb := newTestSink(), newTestSink()
	defer p.register("a", sa)()
	defer p.register("b", sb)()

	a.say("a", "for A only")
	got := waitFor(t, sa.updateCh)
	if text := got.Update.AgentMessageChunk.Content.Text; text == nil || text.Text != "for A only" {
		t.Fatalf("sink A got %+v", got)
	}
	if n := sb.count(); n != 0 {
		t.Fatalf("sink B got %d updates for session a", n)
	}
}

func TestProcExitNotifiesAndRedials(t *testing.T) {
	a := newFakeAgent(sdk.McpCapabilities{Http: true})
	p := newProc("claude", a.dialer(), "run make acp")
	if _, err := p.get(context.Background()); err != nil {
		t.Fatal(err)
	}
	sink := newTestSink()
	defer p.register("s1", sink)()
	a.crash()

	err := waitFor(t, sink.exitedCh)
	if !strings.Contains(err.Error(), "agent exited") {
		t.Fatalf("sink got %v, want an agent exited error", err)
	}
	if _, err := p.get(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := a.dialCount(); got != 2 {
		t.Fatalf("dials = %d, want 2 after the exit", got)
	}
}

func TestProcMissingBinary(t *testing.T) {
	p := newProc("claude", CommandDialer("/nonexistent/claude-agent-acp", nil, "", nil, "claude-acp"),
		"run make acp, then sign in")
	_, err := p.get(context.Background())
	if err == nil {
		t.Fatal("get with a missing binary succeeded")
	}
	if !strings.Contains(err.Error(), "not installed") || !strings.Contains(err.Error(), "run make acp") {
		t.Fatalf("err = %v, want the install hint", err)
	}
	var re *sdk.RequestError
	if errors.As(err, &re) {
		t.Fatalf("err = %v, want a dial error, not a JSON-RPC error", err)
	}
}

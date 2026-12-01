package acp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"squad/llm"
)

// bearerTransport adds the turn's token to every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func testSpecs(names ...string) []llm.ToolSpec {
	specs := make([]llm.ToolSpec, 0, len(names))
	for _, name := range names {
		specs = append(specs, llm.ToolSpec{
			Name: name, Description: name + " tool",
			Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
		})
	}
	return specs
}

func connectToolServer(t *testing.T, s *ToolServer, token, version string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             s.URL(),
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		DisableStandaloneSSE: true,
	}
	var opts *mcp.ClientSessionOptions
	if version != "" {
		opts = &mcp.ClientSessionOptions{ProtocolVersion: version}
	}
	cs, err := client.Connect(context.Background(), transport, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func TestToolServerRejectsBadToken(t *testing.T) {
	s, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	token, revoke := s.Register(testSpecs("echo"), func(context.Context, string, string) (string, bool) {
		return "ok", false
	})

	post := func(tok string) int {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		req, err := http.NewRequest(http.MethodPost, s.URL(), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if got := post(""); got != http.StatusUnauthorized {
		t.Fatalf("no token: status %d, want 401", got)
	}
	if got := post("made-up-token"); got != http.StatusUnauthorized {
		t.Fatalf("unknown token: status %d, want 401", got)
	}
	revoke()
	if got := post(token); got != http.StatusUnauthorized {
		t.Fatalf("revoked token: status %d, want 401", got)
	}
}

func TestToolServerListsOnlyTurnTools(t *testing.T) {
	s, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	call := func(context.Context, string, string) (string, bool) { return "ok", false }

	first, _ := s.Register(testSpecs("echo", "recall"), call)
	cs := connectToolServer(t, s, first, "")
	if got := toolNames(t, cs); !slices.Equal(got, []string{"echo", "recall"}) {
		t.Fatalf("tools = %v, want [echo recall]", got)
	}

	second, _ := s.Register(testSpecs("echo"), call)
	cs2 := connectToolServer(t, s, second, "")
	if got := toolNames(t, cs2); !slices.Equal(got, []string{"echo"}) {
		t.Fatalf("second turn tools = %v, want [echo]", got)
	}
}

func TestToolServerCallReachesFunc(t *testing.T) {
	s, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	type seen struct{ name, args string }
	var calls []seen
	token, _ := s.Register(testSpecs("echo"), func(_ context.Context, name, args string) (string, bool) {
		calls = append(calls, seen{name, args})
		return "hello " + name, strings.Contains(args, "boom")
	})
	cs := connectToolServer(t, s, token, "")

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "echo", Arguments: map[string]any{"q": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].name != "echo" || calls[0].args != `{"q":1}` {
		t.Fatalf("calls = %+v, want echo {\"q\":1}", calls)
	}
	if res.IsError {
		t.Fatal("isError = true, want false")
	}
	if text := res.Content[0].(*mcp.TextContent).Text; text != "hello echo" {
		t.Fatalf("result text = %q", text)
	}

	res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "echo", Arguments: map[string]any{"q": "boom"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("isError = false, want true")
	}
	if text := res.Content[0].(*mcp.TextContent).Text; text != "hello echo" {
		t.Fatalf("error text = %q", text)
	}
}

func TestToolServerLargeResult(t *testing.T) {
	s, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	large := strings.Repeat("aé", 100_000) // 200 KB of page text, not all ASCII
	token, _ := s.Register(testSpecs("fetch_url"), func(context.Context, string, string) (string, bool) {
		return large, false
	})
	cs := connectToolServer(t, s, token, "")
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "fetch_url"})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if text != large {
		t.Fatalf("large result: %d bytes, want %d", len(text), len(large))
	}
}

func TestToolServerLegacyInitialize(t *testing.T) {
	s, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	token, _ := s.Register(testSpecs("echo"), func(context.Context, string, string) (string, bool) {
		return "ok", false
	})
	cs := connectToolServer(t, s, token, "2025-06-18")
	if got := toolNames(t, cs); !slices.Equal(got, []string{"echo"}) {
		t.Fatalf("tools = %v, want [echo]", got)
	}
}

func TestToolServerLoopbackOnly(t *testing.T) {
	s, err := NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if !strings.HasPrefix(s.URL(), "http://127.0.0.1:") {
		t.Fatalf("URL = %q, want a 127.0.0.1 listener", s.URL())
	}
}

package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeAgent is the agent side of ACP over in-memory pipes: a scripted agent
// the tests can drive turn by turn, without a real process.
type fakeAgent struct {
	caps         sdk.McpCapabilities
	authRequired bool
	// newSessionErr is what session/new fails with instead, when set.
	newSessionErr error
	// configOptions is what a new session reports (the model and mode lists).
	configOptions []sdk.SessionConfigOption
	onPrompt      func(ctx context.Context, a *fakeAgent, req sdk.PromptRequest) (sdk.PromptResponse, error)
	onCancel      func(id sdk.SessionId)
	onClose       func(id sdk.SessionId)

	mu      sync.Mutex
	conn    *sdk.AgentSideConnection
	done    chan error
	closers []io.Closer
	dials   int
	news    []sdk.NewSessionRequest
	byID    map[sdk.SessionId]sdk.NewSessionRequest
	prompts []sdk.PromptRequest
	configs []sdk.SetSessionConfigOptionRequest
	cancels []sdk.SessionId
	closes  []sdk.SessionId
	nextID  int

	cancelled chan sdk.SessionId

	resumes   []sdk.ResumeSessionRequest
	resumeErr error
}

func newFakeAgent(caps sdk.McpCapabilities) *fakeAgent {
	return &fakeAgent{caps: caps, cancelled: make(chan sdk.SessionId, 8), byID: map[sdk.SessionId]sdk.NewSessionRequest{}}
}

// dialer hands the client a pair of pipes wired to this fake agent.
func (a *fakeAgent) dialer() Dialer {
	return func(context.Context) (*Conn, error) {
		toAgentR, clientW := io.Pipe()   // the client writes, the agent reads
		clientR, fromAgentW := io.Pipe() // the agent writes, the client reads
		agentConn := sdk.NewAgentSideConnection(a, fromAgentW, toAgentR)
		done := make(chan error, 1)

		a.mu.Lock()
		a.dials++
		a.conn = agentConn
		a.done = done
		a.closers = append(a.closers, clientW, clientR, fromAgentW, toAgentR)
		a.mu.Unlock()

		return &Conn{
			Stdin: clientW, Stdout: clientR, Done: done,
			Kill: func() { a.crash() },
		}, nil
	}
}

// agentConn is the live agent-side connection (nil before the first dial).
func (a *fakeAgent) agentConn() *sdk.AgentSideConnection {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conn
}

func (a *fakeAgent) crash() {
	a.mu.Lock()
	done, closers := a.done, a.closers
	a.done, a.closers = nil, nil
	a.mu.Unlock()
	for _, c := range closers {
		_ = c.Close()
	}
	if done != nil {
		done <- errors.New("crashed")
	}
}

func (a *fakeAgent) dialCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dials
}

func (a *fakeAgent) newSessions() []sdk.NewSessionRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sdk.NewSessionRequest(nil), a.news...)
}

func (a *fakeAgent) configCalls() []sdk.SetSessionConfigOptionRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sdk.SetSessionConfigOptionRequest(nil), a.configs...)
}

func (a *fakeAgent) cancelIDs() []sdk.SessionId {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sdk.SessionId(nil), a.cancels...)
}

func (a *fakeAgent) promptsSeen() []sdk.PromptRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sdk.PromptRequest(nil), a.prompts...)
}

// mcpFor is the app's MCP server as this session was told about it.
func (a *fakeAgent) mcpFor(id sdk.SessionId) (url, token string) {
	a.mu.Lock()
	req, ok := a.byID[id]
	if !ok && len(a.news) > 0 {
		req = a.news[len(a.news)-1]
	}
	a.mu.Unlock()
	for _, srv := range req.McpServers {
		if srv.Http == nil {
			continue
		}
		for _, h := range srv.Http.Headers {
			if strings.EqualFold(h.Name, "Authorization") {
				token = strings.TrimPrefix(h.Value, "Bearer ")
			}
		}
		return srv.Http.Url, token
	}
	return "", ""
}

func (a *fakeAgent) closeIDs() []sdk.SessionId {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sdk.SessionId(nil), a.closes...)
}

// send pushes one session update to the client.
func (a *fakeAgent) send(id sdk.SessionId, u sdk.SessionUpdate) {
	c := a.agentConn()
	if c == nil {
		return
	}
	_ = c.SessionUpdate(context.Background(), sdk.SessionNotification{SessionId: id, Update: u})
}

// say streams one agent message chunk.
func (a *fakeAgent) say(id sdk.SessionId, text string) {
	a.send(id, sdk.SessionUpdate{AgentMessageChunk: &sdk.SessionUpdateAgentMessageChunk{
		Content: sdk.ContentBlock{Text: &sdk.ContentBlockText{Type: "text", Text: text}},
	}})
}

// think streams one thought chunk, which the client must drop.
func (a *fakeAgent) think(id sdk.SessionId, text string) {
	a.send(id, sdk.SessionUpdate{AgentThoughtChunk: &sdk.SessionUpdateAgentThoughtChunk{
		Content: sdk.ContentBlock{Text: &sdk.ContentBlockText{Type: "text", Text: text}},
	}})
}

// toolCall marks where the text splits before the tool runs.
func (a *fakeAgent) toolCall(id sdk.SessionId, name string) {
	a.send(id, sdk.SessionUpdate{ToolCall: &sdk.SessionUpdateToolCall{
		ToolCallId: sdk.ToolCallId(fmt.Sprintf("tc-%s", name)),
		Title:      name,
		Name:       &name,
		Status:     sdk.ToolCallStatusInProgress,
	}})
}

// callMCP is the agent connecting to the app's MCP server, as a real agent
// would: the turn's URL and bearer token, one tool call.
func (a *fakeAgent) callMCP(ctx context.Context, url, token, name string, args map[string]any) (string, bool, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-agent", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             url,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		DisableStandaloneSSE: true,
	}
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return "", false, err
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", false, err
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	return text, res.IsError, nil
}

// askPermission is the agent asking the client before it runs a tool.
func (a *fakeAgent) askPermission(id sdk.SessionId, title string) (sdk.RequestPermissionResponse, error) {
	c := a.agentConn()
	if c == nil {
		return sdk.RequestPermissionResponse{}, errors.New("fake: no connection")
	}
	return c.RequestPermission(context.Background(), sdk.RequestPermissionRequest{
		SessionId: id,
		ToolCall:  sdk.ToolCallUpdate{Title: sdk.PatchSet(title)},
		Options: []sdk.PermissionOption{
			{OptionId: "allow", Name: "Allow", Kind: sdk.PermissionOptionKindAllowOnce},
			{OptionId: "reject", Name: "Reject", Kind: sdk.PermissionOptionKindRejectOnce},
		},
	})
}

// readFile is the agent trying to use the client's file system.
func (a *fakeAgent) readFile(ctx context.Context, id sdk.SessionId, path string) error {
	c := a.agentConn()
	if c == nil {
		return errors.New("fake: no connection")
	}
	_, err := c.ReadTextFile(ctx, sdk.ReadTextFileRequest{SessionId: id, Path: path})
	return err
}

// The sdk.Agent side. The methods the client never calls answer "method not
// found", so an accidental call shows up in the test.

func (a *fakeAgent) Initialize(context.Context, sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	return sdk.InitializeResponse{
		ProtocolVersion:   sdk.ProtocolVersionNumber,
		AgentCapabilities: sdk.AgentCapabilities{McpCapabilities: a.caps},
	}, nil
}

func (a *fakeAgent) Authenticate(context.Context, sdk.AuthenticateRequest) (sdk.AuthenticateResponse, error) {
	return sdk.AuthenticateResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodAuthenticate)
}

func (a *fakeAgent) Logout(context.Context, sdk.LogoutRequest) (sdk.LogoutResponse, error) {
	return sdk.LogoutResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodLogout)
}

func (a *fakeAgent) NewSession(_ context.Context, req sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	a.mu.Lock()
	a.news = append(a.news, req)
	if a.authRequired {
		a.mu.Unlock()
		return sdk.NewSessionResponse{}, sdk.NewAuthRequired(nil)
	}
	if a.newSessionErr != nil {
		err := a.newSessionErr
		a.mu.Unlock()
		return sdk.NewSessionResponse{}, err
	}
	if req.Cwd == "" {
		a.mu.Unlock()
		return sdk.NewSessionResponse{}, sdk.NewInvalidParams(map[string]any{"error": "cwd"})
	}
	a.nextID++
	id := sdk.SessionId(fmt.Sprintf("s%d", a.nextID))
	a.byID[id] = req
	opts := append([]sdk.SessionConfigOption(nil), a.configOptions...)
	a.mu.Unlock()
	return sdk.NewSessionResponse{SessionId: id, ConfigOptions: opts}, nil
}

func (a *fakeAgent) Prompt(ctx context.Context, req sdk.PromptRequest) (sdk.PromptResponse, error) {
	a.mu.Lock()
	a.prompts = append(a.prompts, req)
	a.mu.Unlock()
	if a.onPrompt != nil {
		return a.onPrompt(ctx, a, req)
	}
	return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}, nil
}

func (a *fakeAgent) Cancel(_ context.Context, n sdk.CancelNotification) error {
	a.mu.Lock()
	a.cancels = append(a.cancels, n.SessionId)
	a.mu.Unlock()
	select {
	case a.cancelled <- n.SessionId:
	default:
	}
	if a.onCancel != nil {
		a.onCancel(n.SessionId)
	}
	return nil
}

func (a *fakeAgent) CloseSession(_ context.Context, req sdk.CloseSessionRequest) (sdk.CloseSessionResponse, error) {
	a.mu.Lock()
	a.closes = append(a.closes, req.SessionId)
	onClose := a.onClose
	a.mu.Unlock()
	if onClose != nil {
		onClose(req.SessionId)
	}
	return sdk.CloseSessionResponse{}, nil
}

func (a *fakeAgent) SetSessionConfigOption(_ context.Context, req sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	a.mu.Lock()
	a.configs = append(a.configs, req)
	opts := append([]sdk.SessionConfigOption(nil), a.configOptions...)
	a.mu.Unlock()
	return sdk.SetSessionConfigOptionResponse{ConfigOptions: opts}, nil
}

func (a *fakeAgent) SetSessionMode(context.Context, sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	return sdk.SetSessionModeResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionSetMode)
}

func (a *fakeAgent) DeleteSession(context.Context, sdk.DeleteSessionRequest) (sdk.DeleteSessionResponse, error) {
	return sdk.DeleteSessionResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionDelete)
}

func (a *fakeAgent) ListSessions(context.Context, sdk.ListSessionsRequest) (sdk.ListSessionsResponse, error) {
	return sdk.ListSessionsResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionList)
}

func (a *fakeAgent) ResumeSession(_ context.Context, req sdk.ResumeSessionRequest) (sdk.ResumeSessionResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.resumes = append(a.resumes, req)
	if a.resumeErr != nil {
		return sdk.ResumeSessionResponse{}, a.resumeErr
	}
	a.byID[req.SessionId] = sdk.NewSessionRequest{Cwd: req.Cwd, McpServers: req.McpServers}
	return sdk.ResumeSessionResponse{ConfigOptions: a.configOptions}, nil
}

func (a *fakeAgent) resumesSeen() []sdk.ResumeSessionRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sdk.ResumeSessionRequest(nil), a.resumes...)
}

// askWith sends a permission request with these options and returns the
// client's answer.
func (a *fakeAgent) askWith(id sdk.SessionId, call sdk.ToolCallUpdate, opts []sdk.PermissionOption) (sdk.RequestPermissionResponse, error) {
	c := a.agentConn()
	if c == nil {
		return sdk.RequestPermissionResponse{}, errors.New("fake: no connection")
	}
	return c.RequestPermission(context.Background(), sdk.RequestPermissionRequest{SessionId: id, ToolCall: call, Options: opts})
}

// testSink records what the proc routes to it.
type testSink struct {
	mu      sync.Mutex
	updates []sdk.SessionNotification
	exited_ []error

	updateCh chan sdk.SessionNotification
	exitedCh chan error
}

func newTestSink() *testSink {
	return &testSink{updateCh: make(chan sdk.SessionNotification, 8), exitedCh: make(chan error, 8)}
}

func (s *testSink) update(n sdk.SessionNotification) {
	s.mu.Lock()
	s.updates = append(s.updates, n)
	s.mu.Unlock()
	s.updateCh <- n
}

func (s *testSink) exited(err error) {
	s.mu.Lock()
	s.exited_ = append(s.exited_, err)
	s.mu.Unlock()
	s.exitedCh <- err
}

func (s *testSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.updates)
}

func waitFor[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the fake to arrive")
		var zero T
		return zero
	}
}

package acp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
)

// ErrResumeFailed is a task whose stored session the agent could not resume.
var ErrResumeFailed = errors.New("acp: the session could not be resumed")

// TaskConfig is one coding task's agent: its own process (wrapped in the
// sandbox by Command), its folder, and the session it continues.
type TaskConfig struct {
	Agent   string   // "opencode" (also when empty) or "claude"
	Home    string   // the coding home, absolute (agent-home/<agent>-code)
	Cwd     string   // the workspace, absolute
	Command []string // argv: srt --settings <file> -- env NO_PROXY=... opencode acp --pure
	Env     []string
	Tools   *ToolServer
	// ToolHost replaces 127.0.0.1 in the tool server's URL: inside the
	// sandbox the app is reached through the proxy as "localhost".
	ToolHost  string
	SessionID string // resume this session when set
	// Seed goes first in a new session's first prompt: what a session that
	// could not be resumed had done.
	Seed string
	// TurnTimeout bounds one turn (default 30m); IdleTimeout ends a turn the
	// agent went quiet in (default 90s), paused while a permission waits.
	TurnTimeout time.Duration
	IdleTimeout time.Duration
	// Permit answers the agent's permission requests. Only one-time choices
	// reach the agent; anything else becomes reject_once.
	Permit func(ctx context.Context, req sdk.RequestPermissionRequest) sdk.RequestPermissionResponse
	// OnUpdate sees every session update: tool calls, text, plans.
	OnUpdate func(n sdk.SessionNotification)
	Dial     Dialer // tests; nil starts Command

	flavor *flavor // tests; nil is OpenCode's
}

// TaskModel is a coding task's agent behind llm.Model: one process, one
// session that lasts across turns and is resumed after the process stops.
type TaskModel struct {
	cfg TaskConfig
	m   *Model

	mu         sync.Mutex
	sessionID  sdk.SessionId
	options    []sdk.SessionConfigOption
	model      string // the model last set on the session
	prompted   bool   // the session already holds the persona and history
	dead       bool   // the process exited: the engine starts a new one and resumes
	cur        *turn
	revoke     func()
	unregister func()
}

// NewTask writes the coding home's config and prepares the agent; nothing
// starts until Open.
func NewTask(cfg TaskConfig) (*TaskModel, error) {
	if cfg.Agent == "" {
		cfg.Agent = "opencode"
	}
	var f flavor
	var err error
	switch cfg.Agent {
	case "opencode":
		f = openCodeFlavor
		f.mode = "squad-code"
		f.cleanup = nil // sessions are resumed, never deleted per turn
		err = writeOpenCodeCodeHome(cfg.Home)
	case "claude":
		f = claudeTaskFlavor(cfg.Home)
		err = writeClaudeCodeHome(cfg.Home)
	default:
		return nil, fmt.Errorf("acp: no coding agent %q", cfg.Agent)
	}
	if err != nil {
		return nil, err
	}
	if cfg.flavor != nil {
		f = *cfg.flavor
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 30 * time.Minute
	}
	if cfg.Dial == nil {
		if len(cfg.Command) == 0 {
			return nil, errors.New("acp: task has no command")
		}
		cfg.Dial = CommandDialer(cfg.Command[0], cfg.Command[1:], cfg.Cwd, cfg.Env, cfg.Agent+"-task")
	}
	tm := &TaskModel{cfg: cfg, sessionID: sdk.SessionId(cfg.SessionID)}
	tm.m = newModel(f, Config{
		Home: cfg.Home, Dial: cfg.Dial, Tools: cfg.Tools,
		TurnTimeout: cfg.TurnTimeout, IdleTimeout: cfg.IdleTimeout,
	})
	tm.m.proc.permit = cfg.Permit
	return tm, nil
}

// SessionID is the agent session the task runs in.
func (tm *TaskModel) SessionID() string {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return string(tm.sessionID)
}

// Open starts the agent and resumes the task's session, or opens a new one.
// The app's tools are registered once, for the whole session: the agent keeps
// the MCP server it was given.
func (tm *TaskModel) Open(ctx context.Context, specs []llm.ToolSpec) error {
	conn, err := tm.m.proc.get(ctx)
	if err != nil {
		return err
	}
	var mcp []sdk.McpServer
	revoke := func() {}
	if len(specs) > 0 {
		if tm.cfg.Tools == nil {
			return errors.New("acp: no tool server")
		}
		var token string
		token, revoke = tm.cfg.Tools.Register(specs, tm.call)
		url := tm.cfg.Tools.URL()
		if tm.cfg.ToolHost != "" {
			url = strings.Replace(url, "127.0.0.1", tm.cfg.ToolHost, 1)
		}
		mcp = []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
			Type: "http", Name: "squad", Url: url,
			Headers: []sdk.HttpHeader{{Name: "Authorization", Value: "Bearer " + token}},
		}}}
	}

	id := tm.sessionID
	var options []sdk.SessionConfigOption
	prompted := false
	if id != "" {
		req := sdk.ResumeSessionRequest{SessionId: id, Cwd: tm.cfg.Cwd, McpServers: mcp}
		if tm.m.f.resume != nil {
			req = tm.m.f.resume(id, tm.cfg.Cwd, mcp)
		}
		res, err := conn.ResumeSession(ctx, req)
		if err != nil {
			revoke()
			return fmt.Errorf("%w: %v", ErrResumeFailed, err)
		}
		options, prompted = res.ConfigOptions, true
	} else {
		res, err := conn.NewSession(ctx, tm.m.f.newSession(tm.cfg.Cwd, "", mcp))
		if err != nil {
			revoke()
			if authRequired(err) {
				return tm.m.signedOut()
			}
			return fmt.Errorf("%s agent: session/new: %w", tm.m.f.name, err)
		}
		id, options = res.SessionId, res.ConfigOptions
	}
	unregister := tm.m.proc.register(id, tm)

	tm.mu.Lock()
	tm.sessionID, tm.options, tm.prompted = id, options, prompted
	tm.revoke, tm.unregister = revoke, unregister
	tm.mu.Unlock()

	if tm.m.f.mode != "" {
		if err := tm.set(ctx, conn, "mode", tm.m.f.mode); err != nil {
			return err
		}
	}
	return nil
}

func (tm *TaskModel) set(ctx context.Context, conn *sdk.ClientSideConnection, id, value string) error {
	_, err := conn.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{
		ValueId: &sdk.SetSessionConfigOptionValueId{
			SessionId: tm.sessionID, ConfigId: sdk.SessionConfigId(id), Value: sdk.SessionConfigValueId(value),
		},
	})
	if err != nil {
		return fmt.Errorf("%s agent: %s: %w", tm.m.f.name, id, err)
	}
	return nil
}

// Stream runs one turn in the task's session. The first turn of a new
// session sends the persona and history; every later one, and the first after
// a resume, sends only the newest message: the session holds the rest.
func (tm *TaskModel) Stream(ctx context.Context, req llm.Request, onText func(string)) (llm.Response, error) {
	if onText == nil {
		onText = func(string) {}
	}
	conn, err := tm.m.proc.get(ctx)
	if err != nil {
		return llm.Response{}, err
	}
	tm.mu.Lock()
	id, options, prompted, current := tm.sessionID, tm.options, tm.prompted, tm.model
	tm.mu.Unlock()
	if id == "" {
		return llm.Response{}, errors.New("acp: task session is not open")
	}

	model := tm.m.f.modelID(req.Model)
	if model != current {
		if !selectHas(options, "model", model) || (tm.m.f.offers != nil && !tm.m.f.offers(model)) {
			return llm.Response{}, fmt.Errorf("%s agent has no model %q", tm.m.f.name, model)
		}
		if err := tm.set(ctx, conn, "model", model); err != nil {
			return llm.Response{}, err
		}
	}

	var blocks []sdk.ContentBlock
	if prompted {
		blocks = []sdk.ContentBlock{{Text: &sdk.ContentBlockText{Type: "text", Text: lastMessage(req.Messages)}}}
	} else {
		blocks = tm.m.f.prompt(req.System, Transcript(req.Messages))
		if tm.cfg.Seed != "" {
			blocks = append([]sdk.ContentBlock{{Text: &sdk.ContentBlockText{Type: "text", Text: tm.cfg.Seed}}}, blocks...)
		}
	}

	t := &turn{
		m: tm.m, f: tm.m.f, req: req, onText: onText, conn: conn, ctx: ctx,
		sessionID: id, exitedCh: make(chan error, 1),
	}
	tm.mu.Lock()
	tm.cur, tm.model, tm.prompted = t, model, true
	tm.mu.Unlock()
	defer func() {
		t.endTurn()
		tm.mu.Lock()
		if tm.cur == t {
			tm.cur = nil
		}
		tm.mu.Unlock()
	}()
	return t.prompt(blocks)
}

// lastMessage is the newest message's text: the user's words, or a trigger.
func lastMessage(msgs []llm.Message) string {
	if len(msgs) == 0 {
		return ""
	}
	return msgs[len(msgs)-1].Content
}

func (tm *TaskModel) current() *turn {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.cur
}

// call runs an app tool for the turn running now.
func (tm *TaskModel) call(ctx context.Context, name, args string) (string, bool) {
	t := tm.current()
	if t == nil {
		return stoppedText, true
	}
	return t.call(ctx, name, args)
}

// update is the session's traffic: the feed first, then the turn.
func (tm *TaskModel) update(n sdk.SessionNotification) {
	if tm.cfg.OnUpdate != nil {
		tm.cfg.OnUpdate(n)
	}
	if t := tm.current(); t != nil {
		t.update(n)
	}
}

func (tm *TaskModel) exited(err error) {
	tm.mu.Lock()
	tm.dead = true
	tm.mu.Unlock()
	if t := tm.current(); t != nil {
		t.exited(err)
	}
}

// Exited reports that the agent process died; the session stays stored and
// a new TaskModel can resume it.
func (tm *TaskModel) Exited() bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.dead
}

func (tm *TaskModel) waiting(on bool) {
	if t := tm.current(); t != nil {
		t.waiting(on)
	}
}

// Close stops the agent process. The session stays stored for a resume.
func (tm *TaskModel) Close() error {
	tm.mu.Lock()
	revoke, unregister := tm.revoke, tm.unregister
	tm.revoke, tm.unregister = nil, nil
	tm.mu.Unlock()
	if unregister != nil {
		unregister()
	}
	if revoke != nil {
		revoke()
	}
	return tm.m.Close()
}

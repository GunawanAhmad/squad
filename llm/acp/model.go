package acp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
)

// ErrSignedOut marks a session/new that needs the app home signed in.
var ErrSignedOut = errors.New("agent is not signed in")

// detectTimeout bounds one agent's detection: a hung agent must not hold the
// catalog's refresh forever.
const detectTimeout = 30 * time.Second

// Work folders under the agent home: detection and background jobs have no
// character of their own.
const (
	detectWorkDir = "_detect"
	jobsWorkDir   = "_jobs"
)

// AgentStatus is one agent's detection result: whether it is usable and how to
// fix it when it is not. SignIn is the flavor's install / sign-in hint.
type AgentStatus struct {
	Agent  string // "claude" | "opencode"
	Status string // "ok" | "signed_out" | "missing" | "error"
	Detail string // error text; empty when ok
	SignIn string
}

// ModelInfo is one model the agent offers, as the picker names it.
type ModelInfo struct{ ID, Name, Agent string }

// Config is where an agent lives and how patient the app is with it.
type Config struct {
	Home        string // absolute agent-home/<kind>
	Dial        Dialer // nil: no process; the flavor's constructor sets it
	Tools       *ToolServer
	TurnTimeout time.Duration // default 5m
	IdleTimeout time.Duration // default 90s
	ToolWait    time.Duration // default 1s
	CancelWait  time.Duration // default 5s
}

// flavor is what differs between agents: how a session is set up, how the
// persona and history are sent, which model id the agent knows, and what has
// to be deleted afterwards.
type flavor struct {
	name       string // "claude" | "opencode"
	missing    string // install / sign-in hint
	newSession func(cwd, system string, mcp []sdk.McpServer) sdk.NewSessionRequest
	// resume builds session/resume for a task; nil sends the plain request.
	resume   func(id sdk.SessionId, cwd string, mcp []sdk.McpServer) sdk.ResumeSessionRequest
	prompt   func(system, transcript string) []sdk.ContentBlock
	mode     string // value for config option "mode"; "" = leave it
	modelID  func(model string) string
	pickerID func(value string) string // an agent model value as a picker id
	usage    func(sdk.PromptResponse) llm.Usage
	cleanup  func(home, cwd string, id sdk.SessionId) error
	// lastError is the agent's own last error for a session, read when a
	// turn times out; nil or "" when the agent has none to tell.
	lastError func(home string, id sdk.SessionId) string
	// offers limits the agent's models to the ones the app lists and runs;
	// nil offers all of them.
	offers func(value string) bool
}

// Model is one agent kind behind llm.Model. One process serves every session;
// each Stream call opens its own session and closes it again.
type Model struct {
	f    flavor
	cfg  Config
	proc *proc
}

func newModel(f flavor, cfg Config) *Model {
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 5 * time.Minute
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 90 * time.Second
	}
	if cfg.ToolWait <= 0 {
		cfg.ToolWait = time.Second
	}
	if cfg.CancelWait <= 0 {
		cfg.CancelWait = 5 * time.Second
	}
	return &Model{f: f, cfg: cfg, proc: newProc(f.name, cfg.Dial, f.missing)}
}

// Close kills the agent process.
func (m *Model) Close() error { return m.proc.close() }

// Name is the agent kind ("claude" | "opencode"), which makes *Model a
// Detector for the catalog.
func (m *Model) Name() string { return m.f.name }

// Stream runs one chat turn: a new session in the long-running agent, the
// persona and history as text, the agent's tool calls through the app's MCP
// server, and the session closed again whatever happens.
func (m *Model) Stream(ctx context.Context, req llm.Request, onText func(string)) (llm.Response, error) {
	if onText == nil {
		onText = func(string) {}
	}
	if len(req.Tools) > 0 && m.cfg.Tools == nil {
		return llm.Response{}, errors.New("acp: no tool server")
	}
	conn, err := m.proc.get(ctx)
	if err != nil {
		return llm.Response{}, err
	}

	// Each character gets its own folder, so nothing an agent stores per
	// folder mixes two characters. Jobs have no character: they share _jobs.
	workDir := req.CharacterID
	if workDir == "" {
		workDir = jobsWorkDir
	}
	cwd := filepath.Join(m.cfg.Home, "work", workDir)
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return llm.Response{}, fmt.Errorf("acp: agent work folder: %w", err)
	}

	t := &turn{
		m: m, f: m.f, req: req, onText: onText, conn: conn, ctx: ctx,
		exitedCh: make(chan error, 1),
	}
	// A request with no tools opens no MCP server and registers no token.
	token, revoke := "", func() {}
	var mcpServers []sdk.McpServer
	if len(req.Tools) > 0 {
		token, revoke = m.cfg.Tools.Register(req.Tools, t.call)
		mcpServers = []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
			Type: "http",
			Name: "squad",
			Url:  m.cfg.Tools.URL(),
			Headers: []sdk.HttpHeader{
				{Name: "Authorization", Value: "Bearer " + token},
			},
		}}}
	}
	session, err := conn.NewSession(ctx, m.f.newSession(cwd, req.System, mcpServers))
	if err != nil {
		revoke()
		if authRequired(err) {
			return llm.Response{}, m.signedOut()
		}
		return llm.Response{}, fmt.Errorf("%s agent: session/new: %w", m.f.name, err)
	}
	t.sessionID = session.SessionId
	unregister := m.proc.register(session.SessionId, t)
	defer func() {
		// The prompt has returned: an MCP request still in flight must not run
		// a tool or write rows for a turn that is already answered.
		t.endTurn()
		// In this order: the session ends, the agent's stored transcript goes,
		// and the token stops working. Chat sessions are never resumed.
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if _, err := conn.CloseSession(cctx, sdk.CloseSessionRequest{SessionId: session.SessionId}); err != nil {
			// A dead process fails this too; the turn's own error says more.
			log.Printf("%s agent: session/close %s: %v", m.f.name, session.SessionId, err)
		}
		cancel()
		if m.f.cleanup != nil {
			// The turn is already answered; a leaked session shows up here,
			// it must not fail the reply.
			if err := m.f.cleanup(m.cfg.Home, cwd, session.SessionId); err != nil {
				log.Printf("%s agent: deleting session %s: %v", m.f.name, session.SessionId, err)
			}
		}
		revoke()
		unregister()
	}()

	if err := t.configure(ctx, session.ConfigOptions); err != nil {
		return llm.Response{}, err
	}
	return t.prompt(m.f.prompt(req.System, Transcript(req.Messages)))
}

// stoppedText is what an agent's tool call gets once the turn is over: a normal
// failed result, so the agent can wind down instead of waiting.
const stoppedText = "error: the turn was stopped"

// authRequired reports session/new's sign-in error (-32000).
func authRequired(err error) bool {
	var re *sdk.RequestError
	return errors.As(err, &re) && re.Code == -32000
}

// promptResult is one session/prompt call's outcome.
type promptResult struct {
	resp sdk.PromptResponse
	err  error
}

// turn is one Stream call: its session, its streamed text, and the mutex that
// keeps text and tool calls from interleaving.
//
// mu is held for onText and for the whole Exec call, because both write to the
// turn's one NDJSON stream. The agent's connection delivers every session's
// notifications on a single goroutine, so nothing that does not write may take
// mu: a tool_call update must not wait behind a tool's Exec, or a room's reply
// would wait for a 1:1 chat's fetch_url. A text chunk for the same session
// does wait, because the stream's order depends on it; neither pinned agent
// streams text while its tool runs.
type turn struct {
	m      *Model
	f      flavor
	req    llm.Request
	onText func(string)
	conn   *sdk.ClientSideConnection
	ctx    context.Context // the turn's context: a Stop cancels a running tool

	sessionID sdk.SessionId
	exitedCh  chan error

	mu  sync.Mutex // text buffer and onText only
	buf strings.Builder

	seenMu sync.Mutex
	seen   []string      // tool_call names waiting for their MCP call
	ready  chan struct{} // closed and replaced on every tool_call

	cancelMu  sync.Mutex
	abortErr  error
	cancelled bool
	stepLimit bool
	exitErr   error

	idleMu sync.Mutex
	idle   *time.Timer
	pauses int // app tools, approvals and running commands each hold one
	// running are the agent's shell commands still in progress: a quiet
	// build is not the agent going quiet.
	running map[sdk.ToolCallId]bool
}

// configure sets the mode and the model on the new session. A model the agent
// does not list fails the turn: falling back would answer as another model.
func (t *turn) configure(ctx context.Context, opts []sdk.SessionConfigOption) error {
	set := func(id, value string) error {
		_, err := t.conn.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{
			ValueId: &sdk.SetSessionConfigOptionValueId{
				SessionId: t.sessionID,
				ConfigId:  sdk.SessionConfigId(id),
				Value:     sdk.SessionConfigValueId(value),
			},
		})
		if err != nil {
			return fmt.Errorf("%s agent: %s: %w", t.f.name, id, err)
		}
		return nil
	}
	if t.f.mode != "" {
		if err := set("mode", t.f.mode); err != nil {
			return err
		}
	}
	model := t.f.modelID(t.req.Model)
	if !selectHas(opts, "model", model) || (t.f.offers != nil && !t.f.offers(model)) {
		return fmt.Errorf("%s agent has no model %q", t.f.name, model)
	}
	return set("model", model)
}

// selectValues lists one select option's values, grouped or ungrouped.
func selectValues(opts []sdk.SessionConfigOption, id string) []sdk.SessionConfigSelectOption {
	var out []sdk.SessionConfigSelectOption
	for _, opt := range opts {
		if opt.Select == nil || string(opt.Select.Id) != id {
			continue
		}
		if opt.Select.Options.Ungrouped != nil {
			out = append(out, *opt.Select.Options.Ungrouped...)
		}
		if opt.Select.Options.Grouped != nil {
			for _, group := range *opt.Select.Options.Grouped {
				out = append(out, group.Options...)
			}
		}
	}
	return out
}

// selectHas reports whether opts offers value in the select option id.
func selectHas(opts []sdk.SessionConfigOption, id, value string) bool {
	for _, v := range selectValues(opts, id) {
		if string(v.Value) == value {
			return true
		}
	}
	return false
}

// signedOut is the error a session/new (or prompt) that needs a sign-in gives.
func (m *Model) signedOut() error {
	return fmt.Errorf("%s %w: %s", m.f.name, ErrSignedOut, m.f.missing)
}

// Detect asks the agent which models it offers: one throwaway session in
// work/_detect, the model options from session/new, then the session closed.
// No prompt is sent, so detection costs no tokens.
func (m *Model) Detect(ctx context.Context) (AgentStatus, []ModelInfo) {
	ctx, cancel := context.WithTimeout(ctx, detectTimeout)
	defer cancel()
	st := AgentStatus{Agent: m.f.name, SignIn: m.f.missing}

	conn, err := m.proc.get(ctx)
	if err != nil {
		m.detectFailed(&st, err)
		return st, nil
	}
	cwd := filepath.Join(m.cfg.Home, "work", detectWorkDir)
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		st.Status, st.Detail = "error", fmt.Sprintf("acp: agent work folder: %v", err)
		return st, nil
	}
	session, err := conn.NewSession(ctx, m.f.newSession(cwd, "", nil))
	if err != nil {
		if authRequired(err) {
			err = m.signedOut()
		}
		m.detectFailed(&st, err)
		return st, nil
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if _, err := conn.CloseSession(cctx, sdk.CloseSessionRequest{SessionId: session.SessionId}); err != nil {
			log.Printf("%s agent: session/close %s: %v", m.f.name, session.SessionId, err)
		}
		cancel()
		if m.f.cleanup != nil {
			if err := m.f.cleanup(m.cfg.Home, cwd, session.SessionId); err != nil {
				log.Printf("%s agent: deleting session %s: %v", m.f.name, session.SessionId, err)
			}
		}
	}()

	st.Status = "ok"
	options := selectValues(session.ConfigOptions, "model")
	models := make([]ModelInfo, 0, len(options))
	for _, opt := range options {
		if m.f.offers != nil && !m.f.offers(string(opt.Value)) {
			continue
		}
		models = append(models, ModelInfo{ID: m.f.pickerID(string(opt.Value)), Name: opt.Name, Agent: m.f.name})
	}
	return st, models
}

// detectFailed maps a detection error onto its status.
func (m *Model) detectFailed(st *AgentStatus, err error) {
	switch {
	case errors.Is(err, ErrMissing):
		st.Status = "missing"
	case errors.Is(err, ErrSignedOut):
		st.Status = "signed_out"
	default:
		st.Status = "error"
	}
	st.Detail = err.Error()
}

// prompt sends the turn and waits for it to end, a timeout, or the user's Stop.
func (t *turn) prompt(blocks []sdk.ContentBlock) (llm.Response, error) {
	turnTimer := time.NewTimer(t.m.cfg.TurnTimeout)
	defer turnTimer.Stop()
	t.armIdle()
	defer t.stopIdle()

	// The prompt is not bound to the turn's context: on a cancel or timeout the
	// agent must still get session/cancel and a moment to finish the request.
	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()

	done := make(chan promptResult, 1)
	go func() {
		resp, err := t.conn.Prompt(promptCtx, sdk.PromptRequest{SessionId: t.sessionID, Prompt: blocks})
		done <- promptResult{resp: resp, err: err}
	}()

	var abort error
	select {
	case r := <-done:
		return t.finish(r)
	case err := <-t.exitedCh:
		return t.result(t.f.usage(sdk.PromptResponse{})), err
	case <-t.ctx.Done():
		abort = t.ctx.Err()
	case <-turnTimer.C:
		abort = t.timedOut("turn")
	case <-t.idleC():
		abort = t.timedOut("idle")
	}

	t.abort(abort)
	return t.afterAbort(t.waitPrompt(done, promptCancel))
}

// timedOut is a timeout's error, with the agent's own last error when it has
// one: an agent stuck retrying a provider error stays silent over ACP.
func (t *turn) timedOut(which string) error {
	if t.f.lastError != nil {
		if msg := t.f.lastError(t.m.cfg.Home, t.sessionID); msg != "" {
			return fmt.Errorf("%s agent timed out (%s); last error: %s", t.f.name, which, msg)
		}
	}
	return fmt.Errorf("%s agent timed out (%s)", t.f.name, which)
}

// afterAbort maps the prompt that returned after a cancel or a timeout.
func (t *turn) afterAbort(r promptResult) (llm.Response, error) {
	res := t.result(t.f.usage(r.resp))
	return res, t.abortReason()
}

func (t *turn) abortReason() error {
	t.cancelMu.Lock()
	defer t.cancelMu.Unlock()
	return t.abortErr
}

// waitPrompt waits for the prompt to return after session/cancel, and gives up
// on the request after CancelWait (then after a short grace period).
func (t *turn) waitPrompt(done <-chan promptResult, promptCancel context.CancelFunc) promptResult {
	wait := time.NewTimer(t.m.cfg.CancelWait)
	defer wait.Stop()
	select {
	case r := <-done:
		return r
	case <-wait.C:
		promptCancel()
		select {
		case r := <-done:
			return r
		case <-time.After(time.Second):
			return promptResult{}
		}
	}
}

// abort sends session/cancel once and remembers why.
func (t *turn) abort(err error) {
	t.cancelMu.Lock()
	if t.cancelled {
		t.cancelMu.Unlock()
		return
	}
	t.cancelled, t.abortErr = true, err
	t.cancelMu.Unlock()
	cctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = t.conn.Cancel(cctx, sdk.CancelNotification{SessionId: t.sessionID})
}

// finish maps a prompt that returned without a cancel or a timeout.
func (t *turn) finish(r promptResult) (llm.Response, error) {
	res := t.result(t.f.usage(r.resp))
	if r.err != nil {
		// Claude Code answers session/new and then refuses the prompt until
		// the app home is signed in.
		if authRequired(r.err) {
			return res, t.m.signedOut()
		}
		if err := t.exitErrValue(); err != nil {
			return res, err
		}
		if err := t.abortReason(); err != nil {
			return res, err
		}
		if err := t.ctx.Err(); err != nil {
			return res, err
		}
		return res, fmt.Errorf("%s agent: %w", t.f.name, r.err)
	}
	switch r.resp.StopReason {
	case sdk.StopReasonCancelled:
		if t.stepLimited() {
			return res, nil
		}
		if err := t.exitErrValue(); err != nil {
			return res, err
		}
		if err := t.abortReason(); err != nil {
			return res, err
		}
		return res, t.ctx.Err()
	case sdk.StopReasonMaxTokens, sdk.StopReasonMaxTurnRequests, sdk.StopReasonRefusal:
		return res, fmt.Errorf("%s agent stopped: %s", t.f.name, r.resp.StopReason)
	}
	return res, nil
}

func (t *turn) result(usage llm.Usage) llm.Response {
	return llm.Response{Text: t.text(), Usage: usage}
}

func (t *turn) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}

func (t *turn) stepLimited() bool {
	t.cancelMu.Lock()
	defer t.cancelMu.Unlock()
	return t.stepLimit
}

func (t *turn) exitErrValue() error {
	t.cancelMu.Lock()
	defer t.cancelMu.Unlock()
	return t.exitErr
}

// stopped reports that the turn was cancelled or timed out: no new tool call
// may start, though one already running is allowed to finish its row.
func (t *turn) stopped() bool {
	t.cancelMu.Lock()
	defer t.cancelMu.Unlock()
	return t.cancelled
}

// update is the agent's session/update, on the ACP reader goroutine. Text goes
// to onText under the same mutex Exec holds, so a tool chip always lands after
// the text that came before the call. A tool_call takes only seenMu: it writes
// nothing, and it must not wait behind a tool that is running.
func (t *turn) update(n sdk.SessionNotification) {
	if chunk := n.Update.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
		if text := chunk.Content.Text.Text; text != "" {
			t.mu.Lock()
			t.buf.WriteString(text)
			t.onText(text)
			t.mu.Unlock()
		}
	}
	if call := n.Update.ToolCall; call != nil {
		name := call.Title
		if call.Name != nil && *call.Name != "" {
			name = *call.Name
		}
		t.seenMu.Lock()
		t.seen = append(t.seen, name)
		t.notifyLocked()
		t.seenMu.Unlock()
	}
	t.trackCommand(n)
	// Every update, whatever it was, says the agent is alive.
	t.touch()
}

// notifyLocked wakes the waits for a tool_call update. Caller holds seenMu.
func (t *turn) notifyLocked() {
	if t.ready != nil {
		close(t.ready)
	}
	t.ready = make(chan struct{})
}

// exited is the agent process dying under the session.
func (t *turn) exited(err error) {
	t.cancelMu.Lock()
	t.exitErr = err
	t.cancelMu.Unlock()
	select {
	case t.exitedCh <- err:
	default:
	}
}

// call is the MCP server's CallFunc: one app tool call for this turn.
func (t *turn) call(_ context.Context, name, args string) (string, bool) {
	if t.stopped() {
		return stoppedText, true
	}
	t.waitToolCall(name)
	if t.req.Exec == nil {
		return "error: this turn has no tool executor", true
	}

	// The whole call is under mu: text from before it is complete, and the
	// next chunk lands after the chip. One call at a time also keeps the D3
	// order.
	t.mu.Lock()
	if t.stopped() {
		// Queued behind another call while the turn ended: running it now
		// would write rows for a turn that is already over, or turn a
		// cancelled run into an error.
		t.mu.Unlock()
		return stoppedText, true
	}
	preamble := t.buf.String()
	t.buf.Reset()
	t.pauseIdle()
	text, err := t.req.Exec(t.ctx, preamble, llm.ToolCall{Name: name, Arguments: args})
	t.resumeIdle()
	t.mu.Unlock()

	if errors.Is(err, llm.ErrStepLimit) {
		t.markStepLimit()
		t.abort(nil) // the runner reads limited from its own counter
	}
	return text, err != nil
}

// endTurn closes the turn to new tool calls once the prompt has returned.
func (t *turn) endTurn() {
	t.cancelMu.Lock()
	t.cancelled = true
	t.cancelMu.Unlock()
}

func (t *turn) markStepLimit() {
	t.cancelMu.Lock()
	t.stepLimit = true
	t.cancelMu.Unlock()
}

// waitToolCall waits up to ToolWait for the tool_call update that belongs to
// this call. The MCP call and the ACP update travel different paths, so either
// can arrive first; the text before the call is only complete once the update
// has arrived. An update that misses the wait is left for a later call of the
// same tool, which then takes whatever text has arrived so far.
func (t *turn) waitToolCall(name string) {
	deadline := time.NewTimer(t.m.cfg.ToolWait)
	defer deadline.Stop()
	for {
		t.seenMu.Lock()
		if t.matchSeenLocked(name) {
			t.seenMu.Unlock()
			return
		}
		wait := t.ready
		if wait == nil {
			wait = make(chan struct{})
			t.ready = wait
		}
		t.seenMu.Unlock()
		select {
		case <-wait:
		case <-deadline.C:
			log.Printf("%s agent: no tool_call update for %q within %s", t.f.name, name, t.m.cfg.ToolWait)
			return // take whatever text has arrived
		case <-t.ctx.Done():
			return
		}
	}
}

// matchSeenLocked consumes the first tool_call whose title or name ends in
// name. Caller holds seenMu.
func (t *turn) matchSeenLocked(name string) bool {
	for i, seen := range t.seen {
		if strings.HasSuffix(seen, name) {
			t.seen = append(t.seen[:i], t.seen[i+1:]...)
			return true
		}
	}
	return false
}

// The idle timer pauses while a tool runs: the agent is waiting on the app,
// which is not the agent going quiet.

func (t *turn) armIdle() {
	t.idleMu.Lock()
	defer t.idleMu.Unlock()
	t.idle = time.NewTimer(t.m.cfg.IdleTimeout)
	t.pauses = 0
}

func (t *turn) stopIdle() {
	t.idleMu.Lock()
	defer t.idleMu.Unlock()
	if t.idle != nil {
		t.idle.Stop()
	}
}

func (t *turn) idleC() <-chan time.Time {
	t.idleMu.Lock()
	defer t.idleMu.Unlock()
	return t.idle.C
}

func (t *turn) touch() {
	t.idleMu.Lock()
	defer t.idleMu.Unlock()
	if t.idle == nil {
		return
	}
	if t.pauses > 0 {
		return
	}
	t.idle.Stop()
	t.idle.Reset(t.m.cfg.IdleTimeout)
}

// waiting pauses the idle timer while the user answers a permission request.
func (t *turn) waiting(on bool) {
	if on {
		t.pauseIdle()
	} else {
		t.resumeIdle()
	}
}

func (t *turn) pauseIdle() {
	t.idleMu.Lock()
	defer t.idleMu.Unlock()
	t.pauses++
	if t.idle != nil {
		t.idle.Stop()
	}
}

func (t *turn) resumeIdle() {
	t.idleMu.Lock()
	defer t.idleMu.Unlock()
	if t.pauses > 0 {
		t.pauses--
	}
	if t.idle != nil && t.pauses == 0 {
		t.idle.Stop()
		t.idle.Reset(t.m.cfg.IdleTimeout)
	}
}

// trackCommand pauses the idle timer from a shell command's start until it
// completes or fails.
func (t *turn) trackCommand(n sdk.SessionNotification) {
	if call := n.Update.ToolCall; call != nil && call.Kind == sdk.ToolKindExecute &&
		call.Status != sdk.ToolCallStatusCompleted && call.Status != sdk.ToolCallStatusFailed {
		t.idleMu.Lock()
		if t.running == nil {
			t.running = map[sdk.ToolCallId]bool{}
		}
		started := !t.running[call.ToolCallId]
		t.running[call.ToolCallId] = true
		t.idleMu.Unlock()
		if started {
			t.pauseIdle()
		}
	}
	if up := n.Update.ToolCallUpdate; up != nil {
		status, ok := up.Status.Value()
		if !ok || (status != sdk.ToolCallStatusCompleted && status != sdk.ToolCallStatusFailed) {
			return
		}
		t.idleMu.Lock()
		was := t.running[up.ToolCallId]
		delete(t.running, up.ToolCallId)
		t.idleMu.Unlock()
		if was {
			t.resumeIdle()
		}
	}
}

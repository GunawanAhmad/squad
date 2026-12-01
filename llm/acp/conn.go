package acp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os/exec"
	"strings"
	"sync"
	"syscall"

	sdk "github.com/coder/acp-go-sdk"
)

// ErrMissing marks a dial that found no agent binary.
var ErrMissing = errors.New("agent not installed")

// Conn is one live agent process as the client sees it: where to write, where
// to read, and how it ends.
type Conn struct {
	Stdin  io.WriteCloser
	Stdout io.Reader
	Done   <-chan error // receives once when the process exits
	Kill   func()
}

// Dialer starts an agent process.
type Dialer func(ctx context.Context) (*Conn, error)

// CommandDialer starts bin with args in dir with exactly env. Stderr goes to
// log.Printf with "[<prefix>] " in front. The process gets its own process
// group, and Kill ends the group.
func CommandDialer(bin string, args []string, dir string, env []string, prefix string) Dialer {
	return func(ctx context.Context) (*Conn, error) {
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		cmd.Env = env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		go logStderr(prefix, stderr)

		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		return &Conn{
			Stdin:  stdin,
			Stdout: stdout,
			Done:   done,
			Kill: func() {
				// The process group: the agent's own children must go too.
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			},
		}, nil
	}
}

func logStderr(prefix string, r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		log.Printf("[%s] %s", prefix, sc.Text())
	}
}

// sessionSink receives one session's traffic. The turn implements it: updates
// from the agent and the news that the process died.
type sessionSink interface {
	update(n sdk.SessionNotification)
	exited(err error) // the process died during the session
}

// proc is one live agent: it dials lazily, runs initialize once, and redials
// after an exit. Many sessions share it.
type proc struct {
	name    string
	dial    Dialer
	missing string // where to get the agent, for a missing binary

	mu    sync.Mutex
	conn  *sdk.ClientSideConnection
	kill  func()
	sinks map[sdk.SessionId]sessionSink
}

func newProc(name string, dial Dialer, missing string) *proc {
	return &proc{name: name, dial: dial, missing: missing, sinks: map[sdk.SessionId]sessionSink{}}
}

// get is the process's client connection, dialing and initializing it on first
// use. A dead process's callers wake up through their sink and the next get
// starts a new one.
func (p *proc) get(ctx context.Context) (*sdk.ClientSideConnection, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		return p.conn, nil
	}

	c, err := p.dial(ctx)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s %w: %s", p.name, ErrMissing, p.missing)
		}
		return nil, fmt.Errorf("%s agent: %w", p.name, err)
	}

	sc := sdk.NewClientSideConnection(p, c.Stdin, c.Stdout)
	init, err := sc.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		ClientCapabilities: sdk.ClientCapabilities{
			// No file system and no terminal: the agent asks the app's MCP
			// server for everything it needs.
			Fs:       sdk.FileSystemCapabilities{ReadTextFile: false, WriteTextFile: false},
			Terminal: false,
		},
	})
	if err != nil {
		c.Kill()
		return nil, fmt.Errorf("%s agent: initialize: %w", p.name, err)
	}
	if !init.AgentCapabilities.McpCapabilities.Http {
		c.Kill()
		return nil, fmt.Errorf("%s agent does not support HTTP MCP servers", p.name)
	}

	p.conn, p.kill = sc, c.Kill
	go p.watch(c.Done, sc)
	return sc, nil
}

// watch reports a dead process to every session that was using it, so no turn
// waits on a prompt that will never return.
func (p *proc) watch(done <-chan error, sc *sdk.ClientSideConnection) {
	err := <-done
	p.mu.Lock()
	if p.conn == sc {
		p.conn, p.kill = nil, nil
	}
	sinks := make([]sessionSink, 0, len(p.sinks))
	for _, s := range p.sinks {
		sinks = append(sinks, s)
	}
	p.sinks = map[sdk.SessionId]sessionSink{}
	p.mu.Unlock()

	for _, s := range sinks {
		s.exited(fmt.Errorf("%s agent exited: %v", p.name, err))
	}
}

// register routes one session's updates to s. The returned func unregisters
// it; calling it after the process died is safe.
func (p *proc) register(id sdk.SessionId, s sessionSink) (unregister func()) {
	p.mu.Lock()
	p.sinks[id] = s
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		if p.sinks[id] == s {
			delete(p.sinks, id)
		}
		p.mu.Unlock()
	}
}

// close ends the agent process, and with it every session in it.
func (p *proc) close() error {
	p.mu.Lock()
	kill := p.kill
	p.conn, p.kill = nil, nil
	p.mu.Unlock()
	if kill != nil {
		kill()
	}
	return nil
}

// SessionUpdate routes an update to the session it belongs to, and drops
// updates for sessions this client did not open.
func (p *proc) SessionUpdate(_ context.Context, n sdk.SessionNotification) error {
	p.mu.Lock()
	s := p.sinks[n.SessionId]
	p.mu.Unlock()
	if s != nil {
		s.update(n)
	}
	return nil
}

// RequestPermission answers the agent's own prompt. The app's tools are
// allowed (the real check is the allowlist, D3 and tools.Run in Exec); anything
// else is refused, so no built-in tool can run behind the app's back.
func (p *proc) RequestPermission(_ context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	allowed := false
	if title, ok := req.ToolCall.Title.Value(); ok && strings.Contains(title, "squad") {
		allowed = true
	}
	if name, ok := req.ToolCall.Name.Value(); ok && strings.Contains(name, "squad") {
		allowed = true
	}
	kind := sdk.PermissionOptionKindRejectOnce
	if allowed {
		kind = sdk.PermissionOptionKindAllowOnce
	}
	for _, opt := range req.Options {
		if opt.Kind == kind {
			return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{
				Selected: &sdk.RequestPermissionOutcomeSelected{OptionId: opt.OptionId, Outcome: "selected"},
			}}, nil
		}
	}
	return sdk.RequestPermissionResponse{Outcome: sdk.RequestPermissionOutcome{
		Cancelled: &sdk.RequestPermissionOutcomeCancelled{Outcome: "cancelled"},
	}}, nil
}

// The agent gets no file system, terminal or elicitation from the app: method
// not found says so plainly.

func (p *proc) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodFsReadTextFile)
}

func (p *proc) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodFsWriteTextFile)
}

func (p *proc) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalCreate)
}

func (p *proc) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalKill)
}

func (p *proc) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalOutput)
}

func (p *proc) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalRelease)
}

func (p *proc) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodTerminalWaitForExit)
}

func (p *proc) CreateElicitation(context.Context, sdk.CreateElicitationRequest) (sdk.CreateElicitationResponse, error) {
	return sdk.CreateElicitationResponse{}, sdk.NewMethodNotFound(sdk.ClientMethodElicitationCreate)
}

func (p *proc) CompleteElicitation(context.Context, sdk.CompleteElicitationNotification) error {
	return sdk.NewMethodNotFound(sdk.ClientMethodElicitationComplete)
}

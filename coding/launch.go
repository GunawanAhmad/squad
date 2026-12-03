package coding

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"squad/llm/acp"
)

// Launcher starts a task's agent, OpenCode or Claude Code (picked by the
// coder's provider), like the user's own terminal: their home, their env.
type Launcher struct {
	UserHome  string   // the user's home folder
	UserEnv   []string // the app's environment: the base of the agent's
	OpenCode  string   // the opencode binary, symlinks resolved
	ClaudeACP string   // agent-home/npm/node_modules/.bin/claude-agent-acp
	Tools     *acp.ToolServer
}

// ErrNoCodingAgent is a coder whose model no coding agent runs.
var ErrNoCodingAgent = errors.New("Coding needs an OpenCode or Claude model: pick one in the model menu.")

// taskConfig is the agent's process: the command and the environment. The
// agent gets the user's whole environment, then the app's own values last, so
// they win.
func (l Launcher) taskConfig(s AgentSetup) (acp.TaskConfig, error) {
	kind := s.Character.Provider
	var command, extra []string
	switch kind {
	case "opencode":
		command, extra = []string{l.OpenCode, "acp", "--pure"}, acp.CodeConfigEnv()
	case "claude":
		command, extra = []string{l.ClaudeACP}, acp.ClaudeCodeEnv()
	default:
		return acp.TaskConfig{}, ErrNoCodingAgent
	}
	email := s.Character.ID + "@squad.local"
	env := append([]string{}, l.UserEnv...)
	env = append(env,
		"GIT_AUTHOR_NAME="+s.Character.Name, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+s.Character.Name, "GIT_COMMITTER_EMAIL="+email)
	env = append(env, extra...)
	cwd := s.Task.Cwd
	if cwd == "" {
		cwd = s.Project.Path
	}
	return acp.TaskConfig{
		Agent: kind, Home: l.UserHome, Cwd: cwd, Command: command, Env: env,
		Tools: l.Tools, SessionID: s.SessionID, Seed: s.Seed,
		Permit: s.Permit, OnUpdate: s.OnUpdate,
	}, nil
}

// NewAgent is Engine.NewAgent for real tasks.
func (l Launcher) NewAgent(s AgentSetup) (Agent, error) {
	cfg, err := l.taskConfig(s)
	if err != nil {
		return nil, err
	}
	return acp.NewTask(cfg)
}

// Status says whether coding can run: each agent signed in to the user's own
// setup (OpenCode Go; Claude's credentials file).
func (l Launcher) Status(ctx context.Context) StatusInfo {
	info := StatusInfo{
		OpenCode: AgentStatus{SignIn: "opencode auth login (pick OpenCode Go)"},
		Claude:   AgentStatus{SignIn: "claude auth login"},
	}
	if l.OpenCode != "" {
		cmd := exec.CommandContext(ctx, l.OpenCode, "auth", "list")
		cmd.Env = l.UserEnv
		if out, err := cmd.CombinedOutput(); err == nil && strings.Contains(string(out), "OpenCode Go") {
			info.OpenCode.SignedIn = true
		}
	}
	if _, err := os.Stat(filepath.Join(l.UserHome, ".claude", ".credentials.json")); err == nil {
		info.Claude.SignedIn = true
	}
	return info
}

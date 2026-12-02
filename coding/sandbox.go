package coding

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"squad/llm/acp"
	"squad/store"
)

// Sandbox starts a task's agent inside srt: OpenCode or Claude Code, picked by
// the coder's provider, each in its own coding home, with a policy written
// where the agent can't change it.
type Sandbox struct {
	UserHome  string              // the user's home folder
	AgentHome string              // agent-home (absolute)
	OpenCode  string              // the opencode binary, symlinks resolved
	ClaudeACP string              // agent-home/npm/node_modules/.bin/claude-agent-acp
	PathEnv   string              // the user's $PATH
	LLMHosts  map[string][]string // model API hosts, by agent kind
	Tools     *acp.ToolServer
}

// ErrNoCodingAgent is a coder whose model no coding agent runs.
var ErrNoCodingAgent = errors.New("Coding needs an OpenCode or Claude model: pick one in the model menu.")

// codeHome is an agent kind's coding home: agent-home/<kind>-code.
func (sb Sandbox) codeHome(kind string) string { return filepath.Join(sb.AgentHome, kind+"-code") }
func (sb Sandbox) srt() string {
	return filepath.Join(sb.AgentHome, "npm", "node_modules", ".bin", "srt")
}

// toolServer is the tool server as the box reaches it: through srt's proxy,
// by the name "localhost".
func (sb Sandbox) toolServer() string {
	if sb.Tools == nil {
		return ""
	}
	u, err := url.Parse(sb.Tools.URL())
	if err != nil {
		return ""
	}
	return "localhost:" + u.Port()
}

// Policy is the sandbox a task in the project gets from an agent kind. Claude
// Code's settings file is read-only: it is the only settings source a coding
// session loads, so the agent can't allow its own commands or add hooks.
func (sb Sandbox) Policy(p store.CodeProject, kind string) SrtSettings {
	var bins, locks []string
	switch kind {
	case "opencode":
		if sb.OpenCode != "" {
			bins = append(bins, sb.OpenCode)
		}
	case "claude":
		for _, p := range acp.ClaudeLockedPaths {
			locks = append(locks, filepath.Join(sb.codeHome(kind), p))
		}
	}
	return Policy(PolicyInput{
		Home: sb.UserHome, Folder: p.Path, FolderIsGit: p.IsGit,
		CodeHome: sb.codeHome(kind), AgentNPM: filepath.Join(sb.AgentHome, "npm"),
		PathEnv: sb.PathEnv, Binaries: bins, LLMHosts: sb.LLMHosts[kind], LockFiles: locks,
		ToolServer: sb.toolServer(),
	})
}

// taskConfig is the agent's process: the policy file, the command and the
// environment. The policy lives in agent-home/policies, outside every folder
// the box may write, so the agent can't loosen its own next start.
func (sb Sandbox) taskConfig(s AgentSetup) (acp.TaskConfig, error) {
	kind := s.Character.Provider
	var agent, extra []string
	switch kind {
	case "opencode":
		agent, extra = []string{sb.OpenCode, "acp", "--pure"}, acp.CodeConfigEnv()
	case "claude":
		agent, extra = []string{sb.ClaudeACP}, acp.ClaudeCodeEnv()
	default:
		return acp.TaskConfig{}, ErrNoCodingAgent
	}
	file := filepath.Join(sb.AgentHome, "policies", fmt.Sprintf("task-%d.json", s.Task.ID))
	if err := WritePolicy(file, sb.Policy(s.Project, kind)); err != nil {
		return acp.TaskConfig{}, err
	}
	noProxy := "127.0.0.1,::1" // opencode's own server stays direct; the app is "localhost" via the proxy
	command := append([]string{sb.srt(), "--settings", file, "--",
		"env", "NO_PROXY=" + noProxy, "no_proxy=" + noProxy}, agent...)
	email := s.Character.ID + "@squad.local"
	env := []string{
		"PATH=" + sb.PathEnv, "HOME=" + sb.codeHome(kind),
		"GIT_AUTHOR_NAME=" + s.Character.Name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + s.Character.Name, "GIT_COMMITTER_EMAIL=" + email,
	}
	env = append(env, extra...)
	cwd := s.Task.Cwd
	if cwd == "" {
		cwd = s.Project.Path
	}
	return acp.TaskConfig{
		Agent: kind, Home: sb.codeHome(kind), Cwd: cwd, Command: command, Env: env,
		Tools: sb.Tools, ToolHost: "localhost", SessionID: s.SessionID, Seed: s.Seed,
		Permit: s.Permit, OnUpdate: s.OnUpdate,
	}, nil
}

// NewAgent is Engine.NewAgent for real tasks.
func (sb Sandbox) NewAgent(s AgentSetup) (Agent, error) {
	cfg, err := sb.taskConfig(s)
	if err != nil {
		return nil, err
	}
	return acp.NewTask(cfg)
}

// Status says whether coding can run: srt installed, and each agent's coding
// home signed in (OpenCode Go; Claude's credentials file).
func (sb Sandbox) Status(ctx context.Context) StatusInfo {
	info := StatusInfo{
		OpenCode: AgentStatus{SignIn: "HOME=" + sb.codeHome("opencode") + " opencode auth login (pick OpenCode Go)"},
		Claude:   AgentStatus{SignIn: "HOME=" + sb.codeHome("claude") + " claude auth login"},
	}
	if _, err := os.Stat(sb.srt()); err == nil {
		info.Srt = true
	}
	if sb.OpenCode != "" {
		cmd := exec.CommandContext(ctx, sb.OpenCode, "auth", "list")
		cmd.Env = []string{"PATH=" + sb.PathEnv, "HOME=" + sb.codeHome("opencode")}
		if out, err := cmd.CombinedOutput(); err == nil && strings.Contains(string(out), "OpenCode Go") {
			info.OpenCode.SignedIn = true
		}
	}
	if _, err := os.Stat(filepath.Join(sb.codeHome("claude"), ".claude", ".credentials.json")); err == nil {
		info.Claude.SignedIn = true
	}
	return info
}

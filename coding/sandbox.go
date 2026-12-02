package coding

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"squad/llm/acp"
	"squad/store"
)

// Sandbox starts a task's agent: OpenCode inside srt, in its own coding home,
// with a policy written where the agent can't change it.
type Sandbox struct {
	UserHome  string // the user's home folder
	AgentHome string // agent-home (absolute)
	OpenCode  string // the opencode binary, symlinks resolved
	PathEnv   string // the user's $PATH
	LLMHosts  []string
	Tools     *acp.ToolServer
}

func (sb Sandbox) codeHome() string { return filepath.Join(sb.AgentHome, "opencode-code") }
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

// Policy is the sandbox a task in the project gets.
func (sb Sandbox) Policy(p store.CodeProject) SrtSettings {
	var bins []string
	if sb.OpenCode != "" {
		bins = append(bins, sb.OpenCode)
	}
	return Policy(PolicyInput{
		Home: sb.UserHome, Folder: p.Path, FolderIsGit: p.IsGit,
		CodeHome: sb.codeHome(), AgentNPM: filepath.Join(sb.AgentHome, "npm"),
		PathEnv: sb.PathEnv, Binaries: bins, LLMHosts: sb.LLMHosts, ToolServer: sb.toolServer(),
	})
}

// taskConfig is the agent's process: the policy file, the command and the
// environment. The policy lives in agent-home/policies, outside every folder
// the box may write, so the agent can't loosen its own next start.
func (sb Sandbox) taskConfig(s AgentSetup) (acp.TaskConfig, error) {
	file := filepath.Join(sb.AgentHome, "policies", fmt.Sprintf("task-%d.json", s.Task.ID))
	if err := WritePolicy(file, sb.Policy(s.Project)); err != nil {
		return acp.TaskConfig{}, err
	}
	noProxy := "127.0.0.1,::1" // opencode's own server stays direct; the app is "localhost" via the proxy
	command := []string{sb.srt(), "--settings", file, "--",
		"env", "NO_PROXY=" + noProxy, "no_proxy=" + noProxy, sb.OpenCode, "acp", "--pure"}
	email := s.Character.ID + "@squad.local"
	env := []string{
		"PATH=" + sb.PathEnv, "HOME=" + sb.codeHome(),
		"GIT_AUTHOR_NAME=" + s.Character.Name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + s.Character.Name, "GIT_COMMITTER_EMAIL=" + email,
	}
	env = append(env, acp.CodeConfigEnv()...)
	cwd := s.Task.Cwd
	if cwd == "" {
		cwd = s.Project.Path
	}
	return acp.TaskConfig{
		Home: sb.codeHome(), Cwd: cwd, Command: command, Env: env,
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

// Status says whether coding can run: the coding home signed in to OpenCode
// Go, and srt installed.
func (sb Sandbox) Status(ctx context.Context) StatusInfo {
	info := StatusInfo{SignIn: "HOME=" + sb.codeHome() + " opencode auth login (pick OpenCode Go)"}
	if _, err := os.Stat(sb.srt()); err == nil {
		info.Srt = true
	}
	if sb.OpenCode != "" {
		cmd := exec.CommandContext(ctx, sb.OpenCode, "auth", "list")
		cmd.Env = []string{"PATH=" + sb.PathEnv, "HOME=" + sb.codeHome()}
		if out, err := cmd.CombinedOutput(); err == nil && strings.Contains(string(out), "OpenCode Go") {
			info.SignedIn = true
		}
	}
	return info
}

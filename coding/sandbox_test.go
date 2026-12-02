package coding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"squad/llm/acp"
	"squad/runner"
	"squad/store"
)

func TestSandboxTaskConfig(t *testing.T) {
	home := t.TempDir()
	agentHome := filepath.Join(home, "squad", "agent-home")
	tools, err := acp.NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	defer tools.Close()
	sb := Sandbox{
		UserHome: home, AgentHome: agentHome, OpenCode: "/opt/opencode",
		PathEnv: "/usr/bin", LLMHosts: []string{"opencode.ai"}, Tools: tools,
	}
	folder := filepath.Join(home, "code", "p")
	cfg, err := sb.taskConfig(AgentSetup{
		Task:      store.CodeTask{ID: 7, Cwd: folder},
		Project:   store.CodeProject{ID: 3, Path: folder, IsGit: true},
		Character: runner.Character{ID: "dev", Name: "Dev"},
		SessionID: "ses_1", Seed: "seed",
	})
	if err != nil {
		t.Fatal(err)
	}
	codeHome := filepath.Join(agentHome, "opencode-code")
	if cfg.Home != codeHome || cfg.Cwd != folder || cfg.ToolHost != "localhost" || cfg.SessionID != "ses_1" || cfg.Seed != "seed" {
		t.Fatalf("config: %+v", cfg)
	}

	// srt --settings <file> -- env NO_PROXY=127.0.0.1,::1 no_proxy=127.0.0.1,::1 <opencode> acp --pure
	want := []string{filepath.Join(agentHome, "npm", "node_modules", ".bin", "srt"), "--settings", "", "--",
		"env", "NO_PROXY=127.0.0.1,::1", "no_proxy=127.0.0.1,::1", "/opt/opencode", "acp", "--pure"}
	if len(cfg.Command) != len(want) {
		t.Fatalf("command: %q", cfg.Command)
	}
	for i, w := range want {
		if w != "" && cfg.Command[i] != w {
			t.Fatalf("command[%d] = %q, want %q (%q)", i, cfg.Command[i], w, cfg.Command)
		}
	}
	policyFile := cfg.Command[2]
	if strings.HasPrefix(policyFile, codeHome+string(filepath.Separator)) || strings.HasPrefix(policyFile, folder) {
		t.Fatalf("policy file %s is inside a folder the agent may write", policyFile)
	}
	raw, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	var s SrtSettings
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	port := tools.URL()[strings.LastIndex(tools.URL(), ":")+1:]
	port = strings.SplitN(port, "/", 2)[0]
	if !slices.Contains(s.Network.AllowedDomains, "localhost:"+port) {
		t.Fatalf("tool server not allowed: %v", s.Network.AllowedDomains)
	}
	if !slices.Contains(s.Filesystem.DenyWrite, filepath.Join(folder, ".git")) {
		t.Fatalf("denyWrite: %v", s.Filesystem.DenyWrite)
	}

	env := strings.Join(cfg.Env, "\n")
	for _, w := range []string{"HOME=" + codeHome, "PATH=/usr/bin", "GIT_AUTHOR_NAME=Dev", "GIT_AUTHOR_EMAIL=dev@squad.local",
		"GIT_COMMITTER_NAME=Dev", "GIT_COMMITTER_EMAIL=dev@squad.local"} {
		if !slices.Contains(cfg.Env, w) {
			t.Fatalf("env lacks %s:\n%s", w, env)
		}
	}
	if len(cfg.Env) != 8 || strings.Contains(env, "SSH_AUTH_SOCK") {
		t.Fatalf("env passes more than it should:\n%s", env)
	}

	// The agent's rules come from the environment, which it can't edit: a
	// project opencode.json (an auto-allowed edit) or a planted
	// opencode.jsonc in the coding home must not turn approvals off.
	if !slices.Contains(cfg.Env, "OPENCODE_DISABLE_PROJECT_CONFIG=1") {
		t.Fatalf("project config not disabled:\n%s", env)
	}
	var inline struct {
		Agent map[string]struct {
			Permission map[string]string `json:"permission"`
		} `json:"agent"`
	}
	for _, kv := range cfg.Env {
		if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok {
			if err := json.Unmarshal([]byte(v), &inline); err != nil {
				t.Fatalf("inline config: %v", err)
			}
		}
	}
	if inline.Agent["squad-code"].Permission["bash"] != "ask" || inline.Agent["squad-code"].Permission["external_directory"] != "deny" {
		t.Fatalf("inline config lacks the squad-code rules: %+v", inline)
	}
}

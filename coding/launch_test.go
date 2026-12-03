package coding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm/acp"
	"squad/runner"
	"squad/store"
)

// newLauncher is a Launcher under a temp home, with a fake claude-agent-acp.
func newLauncher(t *testing.T) (Launcher, string) {
	t.Helper()
	home := t.TempDir()
	return Launcher{
		UserHome: home, UserEnv: []string{"HOME=" + home, "SSH_AUTH_SOCK=/s", "PATH=/usr/bin"},
		OpenCode: "/opt/opencode", ClaudeACP: "/x/claude-agent-acp",
	}, home
}

// lastEnv is the value the agent process ends up with for key: os/exec keeps
// the last duplicate.
func lastEnv(env []string, key string) string {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			value = v
		}
	}
	return value
}

func TestOpenCodeTaskConfig(t *testing.T) {
	l, home := newLauncher(t)
	tools, err := acp.NewToolServer()
	if err != nil {
		t.Fatal(err)
	}
	defer tools.Close()
	l.Tools = tools
	permit := func(context.Context, sdk.RequestPermissionRequest) sdk.RequestPermissionResponse {
		return sdk.RequestPermissionResponse{}
	}
	onUpdate := func(sdk.SessionNotification) {}
	folder := filepath.Join(home, "code", "p")
	cfg, err := l.taskConfig(AgentSetup{
		Task:      store.CodeTask{ID: 7, Cwd: folder},
		Project:   store.CodeProject{ID: 3, Path: folder, IsGit: true},
		Character: runner.Character{ID: "dev", Name: "Dev", Provider: "opencode"},
		SessionID: "ses_1", Seed: "seed", Permit: permit, OnUpdate: onUpdate,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent != "opencode" || cfg.Home != home || cfg.Cwd != folder || cfg.SessionID != "ses_1" || cfg.Seed != "seed" {
		t.Fatalf("config: %+v", cfg)
	}
	if cfg.Tools != tools || cfg.Permit == nil || cfg.OnUpdate == nil {
		t.Fatalf("config lost the tool server or its callbacks: %+v", cfg)
	}
	if want := []string{"/opt/opencode", "acp", "--pure"}; !slices.Equal(cfg.Command, want) {
		t.Fatalf("command = %q, want %q", cfg.Command, want)
	}
	env := strings.Join(cfg.Env, "\n")
	for _, w := range []string{"HOME=" + home, "SSH_AUTH_SOCK=/s", "GIT_AUTHOR_NAME=Dev", "GIT_AUTHOR_EMAIL=dev@squad.local",
		"GIT_COMMITTER_NAME=Dev", "GIT_COMMITTER_EMAIL=dev@squad.local"} {
		if !slices.Contains(cfg.Env, w) {
			t.Fatalf("env lacks %s:\n%s", w, env)
		}
	}
	if lastEnv(cfg.Env, "OPENCODE_CONFIG_CONTENT") == "" {
		t.Fatalf("env lacks the app's inline config:\n%s", env)
	}
}

func TestClaudeTaskConfig(t *testing.T) {
	l, home := newLauncher(t)
	folder := filepath.Join(home, "code", "p")
	cfg, err := l.taskConfig(AgentSetup{
		Task:      store.CodeTask{ID: 8, Cwd: folder},
		Project:   store.CodeProject{ID: 3, Path: folder},
		Character: runner.Character{ID: "dev", Name: "Dev", Provider: "claude"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent != "claude" || cfg.Home != home {
		t.Fatalf("config: agent %q home %q", cfg.Agent, cfg.Home)
	}
	if want := []string{l.ClaudeACP}; !slices.Equal(cfg.Command, want) {
		t.Fatalf("command = %q, want %q", cfg.Command, want)
	}
	for _, w := range []string{"HOME=" + home, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "GIT_AUTHOR_NAME=Dev"} {
		if !slices.Contains(cfg.Env, w) {
			t.Fatalf("env lacks %s: %q", w, cfg.Env)
		}
	}
	for _, kv := range cfg.Env {
		if strings.HasPrefix(kv, "OPENCODE_") {
			t.Fatalf("a Claude task got OpenCode's config: %s", kv)
		}
	}
}

func TestAppEnvOverridesUser(t *testing.T) {
	l, home := newLauncher(t)
	l.UserEnv = []string{"HOME=" + home, "PATH=/usr/bin", "GIT_AUTHOR_NAME=Me", "OPENCODE_CONFIG_CONTENT={}"}
	folder := filepath.Join(home, "code", "p")
	cfg, err := l.taskConfig(AgentSetup{
		Task:      store.CodeTask{ID: 7, Cwd: folder},
		Project:   store.CodeProject{ID: 3, Path: folder},
		Character: runner.Character{ID: "dev", Name: "Dev", Provider: "opencode"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := lastEnv(cfg.Env, "GIT_AUTHOR_NAME"); got != "Dev" {
		t.Fatalf("GIT_AUTHOR_NAME = %q, want the app's Dev", got)
	}
	want := ""
	for _, kv := range acp.CodeConfigEnv() {
		if v, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_CONTENT="); ok {
			want = v
		}
	}
	if got := lastEnv(cfg.Env, "OPENCODE_CONFIG_CONTENT"); got != want {
		t.Fatalf("OPENCODE_CONFIG_CONTENT = %q, want the app's %q", got, want)
	}
}

func TestUnknownProviderRefused(t *testing.T) {
	l, home := newLauncher(t)
	folder := filepath.Join(home, "code", "p")
	_, err := l.NewAgent(AgentSetup{
		Task: store.CodeTask{ID: 9, Cwd: folder}, Project: store.CodeProject{ID: 3, Path: folder},
		Character: runner.Character{ID: "dev", Name: "Dev", Provider: "openai"},
	})
	if !errors.Is(err, ErrNoCodingAgent) {
		t.Fatalf("NewAgent: %v, want ErrNoCodingAgent", err)
	}
}

func TestOpenCodeSignedInByAuthList(t *testing.T) {
	for _, tt := range []struct {
		name     string
		out      string
		signedIn bool
	}{
		{"signed-in", "OpenCode Go", true},
		{"signed-out", "OpenAI", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "opencode")
			script := "#!/bin/sh\necho '" + tt.out + "'\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			l := Launcher{UserHome: home, UserEnv: []string{"HOME=" + home, "PATH=/usr/bin"}, OpenCode: bin}
			info := l.Status(context.Background())
			if info.OpenCode.SignedIn != tt.signedIn {
				t.Fatalf("signed in = %v, want %v", info.OpenCode.SignedIn, tt.signedIn)
			}
			if info.OpenCode.SignIn != "opencode auth login (pick OpenCode Go)" {
				t.Fatalf("sign-in hint = %q", info.OpenCode.SignIn)
			}
		})
	}
}

func TestClaudeSignedInByCredentials(t *testing.T) {
	l, _ := newLauncher(t)
	info := l.Status(context.Background())
	if info.Claude.SignedIn || info.Claude.SignIn != "claude auth login" {
		t.Fatalf("before sign-in: %+v", info.Claude)
	}
	if err := os.MkdirAll(filepath.Join(l.UserHome, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.UserHome, ".claude", ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info := l.Status(context.Background()); !info.Claude.SignedIn {
		t.Fatalf("after sign-in: %+v", info.Claude)
	}
}

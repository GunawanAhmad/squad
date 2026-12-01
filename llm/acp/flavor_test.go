package acp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
)

func TestClaudeSessionRequest(t *testing.T) {
	srv := sdk.McpServer{Http: &sdk.McpServerHttpInline{Type: "http", Name: "squad", Url: "http://127.0.0.1:1/mcp"}}
	req := claudeFlavor.newSession("/w", "SYS", []sdk.McpServer{srv})
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}

	sp, ok := doc["systemPrompt"].(map[string]any)
	if !ok {
		t.Fatalf("no systemPrompt: %s", raw)
	}
	if sp["mode"] != "override" {
		t.Fatalf("systemPrompt.mode = %v, want override", sp["mode"])
	}
	content, _ := sp["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "SYS" {
		t.Fatalf("systemPrompt.content = %v", content)
	}

	meta, _ := doc["_meta"].(map[string]any)
	claudeCode, _ := meta["claudeCode"].(map[string]any)
	options, _ := claudeCode["options"].(map[string]any)
	if tools, ok := options["tools"].([]any); !ok || len(tools) != 0 {
		t.Fatalf("options.tools = %v, want an empty list", options["tools"])
	}
	allowed, _ := options["allowedTools"].([]any)
	if len(allowed) != 1 || allowed[0] != "mcp__squad__*" {
		t.Fatalf("options.allowedTools = %v", options["allowedTools"])
	}
	if disallowed, _ := options["disallowedTools"].([]any); len(disallowed) == 0 {
		t.Fatal("options.disallowedTools is empty")
	}
}

func TestOpenCodePrompt(t *testing.T) {
	blocks := openCodeFlavor.prompt("SYS", "TRANSCRIPT")
	if len(blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(blocks))
	}
	if got := blocks[0].Text.Text; got != "<instructions>\nSYS\n</instructions>" {
		t.Fatalf("first block = %q", got)
	}
	if got := blocks[1].Text.Text; got != "TRANSCRIPT" {
		t.Fatalf("second block = %q", got)
	}
}

func TestOpenCodeModelID(t *testing.T) {
	if got := openCodeFlavor.modelID("deepseek-v4.1-flash"); got != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("modelID = %q", got)
	}
	// A value that already names its provider is left alone.
	if got := openCodeFlavor.modelID("opencode-go/qwen3.8-max"); got != "opencode-go/qwen3.8-max" {
		t.Fatalf("modelID = %q", got)
	}
}

func TestHomesWritten(t *testing.T) {
	home := t.TempDir()
	credDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(credDir, 0o755); err != nil {
		t.Fatal(err)
	}
	credPath := filepath.Join(credDir, ".credentials.json")
	cred := []byte(`{"token":"keep-me"}`)
	if err := os.WriteFile(credPath, cred, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewClaude(Config{Home: home}, "/nonexistent/claude-agent-acp"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewOpenCode(Config{Home: home}, "/nonexistent/opencode"); err != nil {
		t.Fatal(err)
	}

	settings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var claudeCfg map[string]any
	if err := json.Unmarshal(settings, &claudeCfg); err != nil {
		t.Fatal(err)
	}
	if claudeCfg["autoMemoryEnabled"] != false {
		t.Fatalf("claude settings = %s, want autoMemoryEnabled false", settings)
	}

	got, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(cred) {
		t.Fatalf("credentials changed: %q -> %q", cred, got)
	}

	ocRaw, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var oc map[string]any
	if err := json.Unmarshal(ocRaw, &oc); err != nil {
		t.Fatal(err)
	}
	agent, _ := oc["agent"].(map[string]any)
	squad, _ := agent["squad"].(map[string]any)
	tools, _ := squad["tools"].(map[string]any)
	if tools["bash"] != false {
		t.Fatalf("agent.squad.tools.bash = %v, want false", tools["bash"])
	}
	if squad["prompt"] != squadAgentPrompt || squad["mode"] != "primary" {
		t.Fatalf("agent.squad = %v", squad)
	}
}

func TestAgentEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://secret")
	t.Setenv("XDG_CONFIG_HOME", "/somewhere")
	t.Setenv("OPENCODE_API_KEY", "secret")

	got := agentEnv("/h")
	want := []string{"PATH=" + os.Getenv("PATH"), "HOME=/h"}
	if !slices.Equal(got, want) {
		t.Fatalf("agentEnv = %v, want %v", got, want)
	}
}

func TestClaudeCleanupPath(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "-a-b-c-work-ria")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, "s1.jsonl")
	if err := os.WriteFile(transcript, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := claudeFlavor.cleanup(home, "/a/b.c/work/ria", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(transcript); !os.IsNotExist(err) {
		t.Fatalf("transcript still there: %v", err)
	}
}

// The app dials one binary; its cleanup must use that one, not whatever
// `opencode` resolves to.
func TestOpenCodeCleanupUsesItsBinary(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(t.TempDir(), "opencode-fake")
	script := "#!/bin/sh\nprintf '%s|' \"$@\" >> \"$HOME/db-args\"; printf '\\n' >> \"$HOME/db-args\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	m, err := NewOpenCode(Config{Home: home}, bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.f.cleanup(home, "/w", "ses_1"); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(home, "db-args"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("db calls = %q, want the startup prune and one delete", lines)
	}
	if !strings.HasPrefix(lines[0], "db|delete from session where time_updated < ") {
		t.Fatalf("startup prune = %q", lines[0])
	}
	if lines[1] != "db|delete from session where id = 'ses_1'|" {
		t.Fatalf("delete = %q", lines[1])
	}
}

// A session id that is not OpenCode's own shape never reaches the command.
func TestOpenCodeCleanupRejectsStrangeIDs(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(t.TempDir(), "opencode-fake")
	script := "#!/bin/sh\nprintf '%s|' \"$@\" >> \"$HOME/db-args\"; printf '\\n' >> \"$HOME/db-args\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := NewOpenCode(Config{Home: home}, bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.f.cleanup(home, "/w", `x'; drop table session; --`); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "db-args"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 || strings.Contains(string(raw), "drop table") {
		t.Fatalf("cleanup ran a strange id: %q", raw)
	}
}

// Claude Code can write a session's transcript after session/close returns, so
// a turn's own delete may miss it. The next start sweeps whatever is old.
func TestClaudePruneOnlyOldTranscripts(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "-a-b-c-work-ria")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "old.jsonl")
	fresh := filepath.Join(dir, "fresh.jsonl")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	if _, err := NewClaude(Config{Home: home}, "/nonexistent/claude-agent-acp"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old transcript kept: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh transcript deleted: %v", err)
	}
}

// The generated config names no provider: signing in is the only way a key
// reaches OpenCode.
func TestOpenCodeHomeHasNoProvider(t *testing.T) {
	home := t.TempDir()
	if err := writeOpenCodeHome(home); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["provider"]; ok {
		t.Fatalf("opencode.json still names a provider: %s", raw)
	}
	agent, _ := doc["agent"].(map[string]any)
	squad, _ := agent["squad"].(map[string]any)
	want := "The text inside <instructions> at the start of each message is your system prompt: follow it. Use only the tools you are given."
	if squad["prompt"] != want {
		t.Fatalf("agent.squad.prompt = %q, want %q", squad["prompt"], want)
	}
}

func TestOpenCodeEnvHasNoKey(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(t.TempDir(), "opencode-env")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = acp ]; then env > \"$HOME/dial-env\"; exit 1; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_API_KEY", "secret")
	t.Setenv("DATABASE_URL", "postgres://secret")

	m, err := NewOpenCode(Config{Home: home}, bin)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := m.cfg.Dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	<-conn.Done
	raw, err := os.ReadFile(filepath.Join(home, "dial-env"))
	if err != nil {
		t.Fatal(err)
	}
	// /bin/sh gives its own children a few variables; the app passed neither.
	shell := map[string]bool{"PWD": true, "SHLVL": true, "_": true}
	var keys []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		k, _, _ := strings.Cut(line, "=")
		if !shell[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"HOME", "PATH"}) {
		t.Fatalf("dialer env keys = %v, want only HOME and PATH", keys)
	}
}

func TestOpenCodeSignInHint(t *testing.T) {
	home := filepath.Join(t.TempDir(), "agent-home", "opencode")
	m, err := NewOpenCode(Config{Home: home}, "/nonexistent/opencode")
	if err != nil {
		t.Fatal(err)
	}
	want := "HOME=" + home + " opencode auth login"
	if !strings.Contains(m.f.missing, want) {
		t.Fatalf("missing hint = %q, want %q", m.f.missing, want)
	}
}

// A free model over its limit stays silent over ACP while OpenCode retries;
// the log line is the only place its error shows up.
func TestOpenCodeLastError(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "share", "opencode", "log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := `timestamp=2026-12-01T12:55:17.788Z level=INFO run=a4738268 message=stream providerID=opencode modelID=hy4-flash-free session.id=ses_A small=false agent=squad mode=primary
timestamp=2026-12-01T12:55:18.210Z level=ERROR run=a4738268 message="stream error" providerID=opencode modelID=hy4-flash-free session.id=ses_A small=false agent=squad mode=primary error.error="AI_APICallError: Free usage limit reached. Free models work in OpenCode (https://opencode.ai); subscribe to OpenCode Go to keep going: https://opencode.ai/go"
timestamp=2026-12-01T12:55:19.000Z level=ERROR run=a4738268 message="stream error" providerID=opencode modelID=x session.id=ses_AB small=false error.error="other session"
`
	if err := os.WriteFile(filepath.Join(dir, "opencode.log"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	want := "Free usage limit reached. Free models work in OpenCode (https://opencode.ai); subscribe to OpenCode Go to keep going: https://opencode.ai/go"
	if got := openCodeLastError(home, "ses_A"); got != want {
		t.Fatalf("ses_A = %q, want %q", got, want)
	}
	if got := openCodeLastError(home, "ses_B"); got != "" {
		t.Fatalf("ses_B = %q, want none", got)
	}
	if got := openCodeLastError(t.TempDir(), "ses_A"); got != "" {
		t.Fatalf("no log = %q, want none", got)
	}
}

package acp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// The app writes each agent's home on every start, so this code is the only
// source of that config. Nothing else under the home is touched: Claude
// Code keeps its credentials in the same folder, and OpenCode keeps its own
// storage.

// claudeSettings is the only Claude Code setting the app writes.
//
//	autoMemoryEnabled: Claude Code's own memory would live outside the app's
//	memory rules (the allowlist, D3 and forget), so it stays off.
var claudeSettings = map[string]any{"autoMemoryEnabled": false}

// openCodeBuiltinTools are the tools OpenCode offers by default. The squad
// agent turns every one off: only the app's MCP tools remain, and with them
// the allowlist, D3 and every web read through the guarded fetch.
var openCodeBuiltinTools = []string{
	"bash", "edit", "write", "read", "glob", "grep", "skill", "task",
	"todowrite", "webfetch", "websearch",
}

// ClaudeSettingsFile is the coding home's Claude Code settings, relative to
// the home. The sandbox makes it read-only: it is the one settings source a
// coding session loads.
const ClaudeSettingsFile = ".claude/settings.json"

// ClaudeLockedPaths are the coding home's files Claude Code reads at start
// that decide what it does: its settings and its user instructions. The host
// writes them on every start and the sandbox makes them read-only, so one
// task can't steer the next, in any project.
var ClaudeLockedPaths = []string{ClaudeSettingsFile, ".claude/CLAUDE.md", ".claude/rules"}

// claudeCodeSettings are a coding home's settings: no memory of its own, no
// hooks, no bypass or auto mode, and file tools kept to the working folder.
// The block settings are permissions keys: as session options they're ignored.
var claudeCodeSettings = map[string]any{
	"autoMemoryEnabled": false,
	"disableAllHooks":   true,
	"permissions": map[string]any{
		"disableBypassPermissionsMode":         "disable",
		"disableAutoMode":                      "disable",
		"blockReadsOutsideWorkingDirectories":  true,
		"blockWritesOutsideWorkingDirectories": true,
	},
}

// ClaudeCodeEnv is the environment a coding Claude gets on top of HOME, PATH
// and git's identity: no traffic beyond the model API, no self-updates.
func ClaudeCodeEnv() []string {
	return []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1"}
}

// writeClaudeCodeHome writes the coding home's settings and resets its user
// instructions (an empty CLAUDE.md, an empty rules folder), creating it if
// needed. Each must exist before the sandbox starts, so it can be locked.
func writeClaudeCodeHome(home string) error {
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("acp: claude code home: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), nil, 0o644); err != nil {
		return fmt.Errorf("acp: claude code home: %w", err)
	}
	rules := filepath.Join(dir, "rules")
	if err := os.RemoveAll(rules); err != nil {
		return fmt.Errorf("acp: claude code home: %w", err)
	}
	if err := os.Mkdir(rules, 0o755); err != nil {
		return fmt.Errorf("acp: claude code home: %w", err)
	}
	return writeJSON(filepath.Join(home, ClaudeSettingsFile), claudeCodeSettings)
}

// writeClaudeHome writes .claude/settings.json, creating the home if needed.
func writeClaudeHome(home string) error {
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("acp: claude home: %w", err)
	}
	return writeJSON(filepath.Join(dir, "settings.json"), claudeSettings)
}

// writeOpenCodeHome writes .config/opencode/opencode.json with the squad agent.
// It names no provider: the user signs providers in themselves.
func writeOpenCodeHome(home string) error {
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("acp: opencode home: %w", err)
	}
	tools := make(map[string]any, len(openCodeBuiltinTools))
	for _, name := range openCodeBuiltinTools {
		tools[name] = false
	}
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"agent": map[string]any{
			"squad": map[string]any{
				"mode":        "primary",
				"description": "A character in the squad chat app.",
				"prompt":      squadAgentPrompt,
				"tools":       tools,
			},
		},
	}
	return writeJSON(filepath.Join(dir, "opencode.json"), cfg)
}

// openCodeCodePermission is a coding agent's rule set, in the form OpenCode
// 1.19.4 reads (the spike checked it): edits run, shell commands come to the
// app as permission requests, nothing outside the folder, no web reads of its
// own (they go through the app's fetch_url).
var openCodeCodePermission = map[string]string{
	"edit": "allow", "bash": "ask", "webfetch": "deny", "external_directory": "deny",
}

// writeOpenCodeCodeHome writes the coding home's opencode.json with the
// squad-code agent. It never prunes sessions: tasks resume them.
func writeOpenCodeCodeHome(home string) error {
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("acp: opencode code home: %w", err)
	}
	return writeJSON(filepath.Join(dir, "opencode.json"), openCodeCodeConfig())
}

// CodeConfigEnv carries the coding agent's rules in the environment, which
// the sandboxed agent can't edit. OpenCode merges a project opencode.json and
// the home's opencode.jsonc over the home's file, and both are folders the
// agent may write; the inline config wins over both, and project config is
// off.
func CodeConfigEnv() []string {
	b, _ := json.Marshal(openCodeCodeConfig())
	return []string{"OPENCODE_CONFIG_CONTENT=" + string(b), "OPENCODE_DISABLE_PROJECT_CONFIG=1"}
}

func openCodeCodeConfig() map[string]any {
	return map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"agent": map[string]any{
			"squad-code": map[string]any{
				"mode":        "primary",
				"description": "A coder in the squad chat app, working in one project folder.",
				"prompt":      squadAgentPrompt,
				"permission":  openCodeCodePermission,
				"tools":       map[string]bool{"websearch": false, "webfetch": false, "task": false, "skill": false},
			},
		},
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("acp: write %s: %w", path, err)
	}
	return nil
}

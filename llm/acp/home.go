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

// writeClaudeHome writes .claude/settings.json, creating the home if needed.
func writeClaudeHome(home string) error {
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("acp: claude home: %w", err)
	}
	return writeJSON(filepath.Join(dir, "settings.json"), claudeSettings)
}

// writeOpenCodeHome writes .config/opencode/opencode.json with the squad agent
// and the Go provider's key.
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
		"provider": map[string]any{
			openCodeGoProvider: map[string]any{
				"options": map[string]any{"apiKey": "{env:OPENCODE_API_KEY}"},
			},
		},
	}
	return writeJSON(filepath.Join(dir, "opencode.json"), cfg)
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

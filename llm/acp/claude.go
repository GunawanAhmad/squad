package acp

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
)

// claudeBuiltins are Claude Code's own tools, as the installed adapter listed
// them when nothing was switched off (Task 1's probe). tools: [] is what
// removes them; this list is the backstop, so a preset that creeps back in
// still cannot give a character a shell, the file system, or its own web
// access around the allowlist and D3.
var claudeBuiltins = []string{
	"Agent", "Bash", "Edit", "Glob", "Grep", "ListAgents", "Read",
	"ReportFindings", "ScheduleWakeup", "Skill", "Task", "ToolSearch", "Write",
	"NotebookEdit", "WebFetch", "WebSearch", "TodoWrite",
	"CronCreate", "CronDelete", "CronList", "DesignSync", "EnterPlanMode",
	"EnterWorktree", "ExitPlanMode", "ExitWorktree", "McpTaskCheck", "Monitor",
	"PushNotification", "RemoteTrigger", "SendMessage", "SendToProject",
	"SendToProjectContext", "TaskStop", "AskUserQuestion", "BashOutput",
	"KillShell",
}

// claudeFlavor is Claude Code over claude-agent-acp. The ACP systemPrompt
// override replaces Claude Code's own prompt; MCP tools are pre-allowed so the
// agent does not ask permission for each one.
var claudeFlavor = flavor{
	name:     "claude",
	missing:  "run make acp, then HOME=<home> claude auth login",
	mode:     "",
	modelID:  func(model string) string { return model }, // opus, sonnet, haiku
	pickerID: func(value string) string { return "claude/" + value },
	cleanup:  claudeCleanup,
	newSession: func(cwd, system string, mcp []sdk.McpServer) sdk.NewSessionRequest {
		meta, _ := sdk.NewMeta(map[string]any{"claudeCode": map[string]any{
			"options": map[string]any{
				"tools":           []string{},
				"disallowedTools": claudeBuiltins,
				"allowedTools":    []string{"mcp__squad__*"},
				// Only the MCP servers this session is given: the signed-in
				// account's connectors must not start or offer tools.
				"strictMcpConfig": true,
			},
		}})
		return sdk.NewSessionRequest{
			Cwd:        cwd,
			McpServers: mcp,
			Meta:       meta,
			SystemPrompt: &sdk.SystemPrompt{
				Mode:    sdk.SystemPromptModeOverride,
				Content: []sdk.ContentBlock{{Text: &sdk.ContentBlockText{Type: "text", Text: system}}},
			},
		}
	},
	prompt: func(_, transcript string) []sdk.ContentBlock {
		return []sdk.ContentBlock{{Text: &sdk.ContentBlockText{Type: "text", Text: transcript}}}
	},
	usage: func(resp sdk.PromptResponse) llm.Usage {
		return sdkUsage(resp)
	},
}

// claudeCodeTools are the built-ins a coding task keeps: the shell, the file
// tools and its todo list. No web access of its own (fetch_url keeps D3), no
// subagents, worktrees or skills.
var claudeCodeTools = []string{"Bash", "BashOutput", "KillShell", "Edit", "Write", "Read", "Glob", "Grep", "NotebookEdit", "TodoWrite"}

// claudeTaskMeta is a coding session's options (spec: Claude's coding session
// options). Sent on session/new and again on session/resume, so a resumed
// session never falls back to Claude Code's defaults.
func claudeTaskMeta() sdk.Meta {
	var off []string
	for _, name := range claudeBuiltins {
		if !slices.Contains(claudeCodeTools, name) {
			off = append(off, name)
		}
	}
	meta, _ := sdk.NewMeta(map[string]any{"claudeCode": map[string]any{
		"options": map[string]any{
			"tools":           claudeCodeTools,
			"disallowedTools": off,
			"allowedTools":    []string{"mcp__squad__*"},
			"strictMcpConfig": true,
			// Only the coding home's settings, which the sandbox locks: a
			// project's .claude/settings.json can't allow commands or add hooks.
			// The block-outside-folder rules are permissions settings, in the
			// locked settings file (claudeCodeSettings).
			"settingSources":                  []string{"user"},
			"allowDangerouslySkipPermissions": false,
		},
	}})
	return meta
}

// claudeTaskFlavor is Claude Code as a coding agent: its own coding prompt
// (no override; the persona goes in the first prompt), edits accepted, and
// sessions kept for resume.
func claudeTaskFlavor(home string) flavor {
	f := claudeFlavor
	f.mode = "acceptEdits"
	f.cleanup = nil
	f.missing = fmt.Sprintf("HOME=%s claude auth login", home)
	f.prompt = openCodeFlavor.prompt
	f.newSession = func(cwd, _ string, mcp []sdk.McpServer) sdk.NewSessionRequest {
		return sdk.NewSessionRequest{Cwd: cwd, McpServers: mcp, Meta: claudeTaskMeta()}
	}
	f.resume = func(id sdk.SessionId, cwd string, mcp []sdk.McpServer) sdk.ResumeSessionRequest {
		return sdk.ResumeSessionRequest{SessionId: id, Cwd: cwd, McpServers: mcp, Meta: claudeTaskMeta()}
	}
	return f
}

// NewClaude is the Claude Code model, with its home written first.
func NewClaude(cfg Config, bin string) (*Model, error) {
	if err := writeClaudeHome(cfg.Home); err != nil {
		return nil, err
	}
	if bin == "" {
		bin = "claude-agent-acp"
	}
	if cfg.Dial == nil {
		cfg.Dial = CommandDialer(bin, nil, cfg.Home, agentEnv(cfg.Home), "claude-acp")
	}
	f := claudeFlavor
	// The sign-in command the error names must work as printed: this home.
	f.missing = fmt.Sprintf("run make acp, then HOME=%s claude auth login", cfg.Home)
	pruneClaudeTranscripts(cfg.Home)
	return newModel(f, cfg), nil
}

// pruneClaudeTranscripts deletes transcripts a crash or a late flush left in
// the agent home. Claude Code writes a session's .jsonl while ending the
// session, sometimes after session/close has returned, so the per-turn delete
// can miss one; this bounds whatever it misses. Only old files go: a second
// app instance on the same home keeps its live sessions.
func pruneClaudeTranscripts(home string) {
	cutoff := time.Now().Add(-pruneAge)
	paths, err := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
	if err != nil {
		log.Printf("claude: pruning transcripts: %v", err)
		return
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("claude: pruning transcript %s: %v", path, err)
		}
	}
}

// claudeCleanup deletes the session's transcript, so a chat's turns never pile
// up in the app's Claude Code home. Claude Code also stores subagent
// transcripts and tool results under a folder named after the session.
func claudeCleanup(home, cwd string, id sdk.SessionId) error {
	dir := filepath.Join(home, ".claude", "projects", claudeProjectDir(cwd))
	if err := os.Remove(filepath.Join(dir, string(id)+".jsonl")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.RemoveAll(filepath.Join(dir, string(id)))
	return nil
}

// claudeProjectDir is how Claude Code names a cwd's folder: every character
// that is not a letter or a digit becomes a dash.
func claudeProjectDir(cwd string) string {
	var b strings.Builder
	for _, r := range cwd {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

// sdkUsage reads the token counts an ACP agent reported for a prompt.
func sdkUsage(resp sdk.PromptResponse) llm.Usage {
	if resp.Usage == nil {
		return llm.Usage{}
	}
	return llm.Usage{
		InputTokens:  int(resp.Usage.InputTokens),
		OutputTokens: int(resp.Usage.OutputTokens),
	}
}

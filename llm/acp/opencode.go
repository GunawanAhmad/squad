package acp

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"squad/llm"
)

// squadAgentPrompt is OpenCode's squad agent. OpenCode 1.19.4 ignores the ACP
// systemPrompt, so the persona and history travel in the message instead; this
// fixed prompt tells the agent how to read them. It stays neutral because both
// chats and background jobs use this agent.
const squadAgentPrompt = "The text inside <instructions> at the start of each message is your system prompt: follow it. Use only the tools you are given."

// openCodeSessionIDRe is what cleanup accepts into its SQL: ACP session ids are
// ses_... strings, and nothing else may reach the shell.
var openCodeSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// openCodeFlavor is OpenCode over `opencode acp --pure`. Its own prompt is
// ignored by the version the app targets, so the persona goes first in the
// message, and the fixed squad agent is picked as the session mode.
var openCodeFlavor = flavor{
	name:    "opencode",
	missing: "install opencode (https://opencode.ai), then run HOME=<home> opencode auth login",
	mode:    "squad",
	modelID: func(model string) string {
		if strings.Contains(model, "/") {
			return model
		}
		return llm.OpenCodeGoPrefix + model
	},
	pickerID:  func(value string) string { return value },
	usage:     sdkUsage,
	cleanup:   openCodeCleanup,
	lastError: openCodeLastError,
	// shortcut: OpenCode Go only, so a sign-in to another provider (OpenCode
	// Models bills pay-as-you-go credits) never reaches a picker or a turn;
	// widen it when the Models screen chooses providers.
	offers: func(value string) bool { return strings.HasPrefix(value, llm.OpenCodeGoPrefix) },
	newSession: func(cwd, _ string, mcp []sdk.McpServer) sdk.NewSessionRequest {
		return sdk.NewSessionRequest{Cwd: cwd, McpServers: mcp}
	},
	prompt: func(system, transcript string) []sdk.ContentBlock {
		return []sdk.ContentBlock{
			{Text: &sdk.ContentBlockText{Type: "text", Text: "<instructions>\n" + system + "\n</instructions>"}},
			{Text: &sdk.ContentBlockText{Type: "text", Text: transcript}},
		}
	},
}

// NewOpenCode is the OpenCode model, with its home written first.
func NewOpenCode(cfg Config, bin string) (*Model, error) {
	if err := writeOpenCodeHome(cfg.Home); err != nil {
		return nil, err
	}
	if bin == "" {
		bin = "opencode"
	}
	if cfg.Dial == nil {
		cfg.Dial = CommandDialer(bin, []string{"acp", "--pure"}, cfg.Home, agentEnv(cfg.Home), "opencode-acp")
	}
	f := openCodeFlavor
	// The sign-in command the errors and the Models screen name must work as
	// printed: this home.
	f.missing = "install opencode (https://opencode.ai), then run HOME=" + cfg.Home + " opencode auth login and pick OpenCode Go"
	// Cleanup must use the same binary the app dials, not whatever `opencode`
	// resolves to now.
	f.cleanup = func(home, _ string, id sdk.SessionId) error {
		return openCodeCleanup(bin, home, id)
	}
	pruneOpenCodeSessions(bin, cfg.Home)
	return newModel(f, cfg), nil
}

// pruneOpenCodeSessions deletes the sessions a crash left in the agent home.
// A turn deletes its own session, so anything this old is finished; the age
// keeps a sweep from touching a session another app instance on the same home
// is still running.
//
// Shortcut: it wipes every old session in the home. Narrow it when task
// sessions share this home.
func pruneOpenCodeSessions(bin, home string) {
	cutoff := time.Now().Add(-pruneAge).UnixMilli()
	if err := openCodeDB(bin, home, fmt.Sprintf("delete from session where time_updated < %d", cutoff)); err != nil {
		log.Printf("opencode: pruning stored sessions: %v", err)
	}
}

// pruneAge is how long a session must have been idle before the startup sweep
// may delete it: twice the longest a turn can run.
const pruneAge = 10 * time.Minute

// openCodeCleanup deletes the session from OpenCode's own storage. It has no
// session/delete, and session/close leaves the conversation in its database:
// without this, every chat turn would stay there (and outlive a forget).
func openCodeCleanup(bin, home string, id sdk.SessionId) error {
	sid := string(id)
	if !openCodeSessionIDRe.MatchString(sid) {
		return nil
	}
	return openCodeDB(bin, home, "delete from session where id = '"+sid+"'")
}

// openCodeLastError is the session's last "stream error" from OpenCode's log.
// OpenCode retries a provider error it thinks will pass (the free tier's usage
// limit among them) for as long as the server's retry-after says, and neither
// ACP nor its database shows that: only the log has it.
//
// shortcut: reads the one opencode.log that 1.19.4 writes, whole; follow
// rotation if a later version splits the log.
func openCodeLastError(home string, id sdk.SessionId) string {
	raw, err := os.ReadFile(filepath.Join(home, ".local", "share", "opencode", "log", "opencode.log"))
	if err != nil || id == "" {
		return ""
	}
	session := "session.id=" + string(id) + " "
	const key = ` error.error=`
	last := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.Contains(line, `message="stream error"`) || !strings.Contains(line, session) {
			continue
		}
		i := strings.Index(line, key)
		if i < 0 {
			continue
		}
		v := line[i+len(key):]
		if q, err := strconv.QuotedPrefix(v); err == nil {
			v, _ = strconv.Unquote(q)
		}
		last = strings.TrimPrefix(v, "AI_APICallError: ")
	}
	return last
}

// openCodeDB runs one statement against OpenCode's database.
func openCodeDB(bin, home, query string) error {
	cmd := exec.Command(bin, "db", query)
	cmd.Dir = home
	// No app environment: deleting a row needs none of it.
	cmd.Env = agentEnv(home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// agentEnv is the whole environment an agent gets: PATH from the app's own and
// HOME. Nothing else, whatever the app holds. Keys stay in each agent's own
// sign-in, so a provider key in the user's shell is never picked up.
func agentEnv(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
}

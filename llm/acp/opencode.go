package acp

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	sdk "github.com/coder/acp-go-sdk"
)

// openCodeGoProvider is the OpenCode Go gateway's provider id. Its models show
// up as "<id>/deepseek-v4.1-flash" once the CLI has OPENCODE_API_KEY.
const openCodeGoProvider = "opencode-go"

// squadAgentPrompt is OpenCode's squad agent. OpenCode 1.19.4 ignores the ACP
// systemPrompt, so the persona and history travel in the message instead; this
// fixed prompt tells the agent how to read them.
const squadAgentPrompt = "You are a character in a chat app. The text inside <instructions> at the start of each message is your persona, memory and situation: follow it as your system prompt. Use only the tools you are given. Reply in plain conversational text."

// openCodeSessionIDRe is what cleanup accepts into its SQL: ACP session ids are
// ses_... strings, and nothing else may reach the shell.
var openCodeSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// openCodeFlavor is OpenCode over `opencode acp --pure`. Its own prompt is
// ignored by the version the app targets, so the persona goes first in the
// message, and the fixed squad agent is picked as the session mode.
var openCodeFlavor = flavor{
	name:    "opencode",
	missing: "install opencode (https://opencode.ai) and set OPENCODE_API_KEY",
	mode:    "squad",
	modelID: func(model string) string {
		if strings.Contains(model, "/") {
			return model
		}
		return openCodeGoProvider + "/" + model
	},
	usage:   sdkUsage,
	cleanup: openCodeCleanup,
	newSession: func(cwd, _ string, mcp sdk.McpServer) sdk.NewSessionRequest {
		return sdk.NewSessionRequest{Cwd: cwd, McpServers: []sdk.McpServer{mcp}}
	},
	prompt: func(system, transcript string) []sdk.ContentBlock {
		return []sdk.ContentBlock{
			{Text: &sdk.ContentBlockText{Type: "text", Text: "<instructions>\n" + system + "\n</instructions>"}},
			{Text: &sdk.ContentBlockText{Type: "text", Text: transcript}},
		}
	},
}

// NewOpenCode is the OpenCode model, with its home written first.
func NewOpenCode(cfg Config, bin string, apiKey string) (*Model, error) {
	if err := writeOpenCodeHome(cfg.Home); err != nil {
		return nil, err
	}
	if bin == "" {
		bin = "opencode"
	}
	if cfg.Dial == nil {
		cfg.Dial = CommandDialer(bin, []string{"acp", "--pure"}, cfg.Home,
			agentEnv(cfg.Home, "OPENCODE_API_KEY="+apiKey), "opencode-acp")
	}
	f := openCodeFlavor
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

// openCodeDB runs one statement against OpenCode's database.
func openCodeDB(bin, home, query string) error {
	cmd := exec.Command(bin, "db", query)
	cmd.Dir = home
	// No app environment, and no OPENCODE_API_KEY: deleting a row needs
	// neither.
	cmd.Env = agentEnv(home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// agentEnv is the whole environment an agent gets: PATH from the app's own,
// HOME, and the keys the flavor names. Nothing else, whatever the app holds.
func agentEnv(home string, extra ...string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	return append(env, extra...)
}

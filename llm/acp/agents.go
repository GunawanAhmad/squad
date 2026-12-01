package acp

import (
	"errors"
	"path/filepath"

	"squad/llm"
)

// Agents is everything the app runs agents with: both kinds, the MCP server
// their tools travel over, and the catalog detection fills. main.go and the
// evals build this one way, so both run exactly what the other runs.
type Agents struct {
	Claude, OpenCode *Model
	Tools            *ToolServer
	Catalog          *Catalog // Claude's models first
}

// Open builds both agents under an absolute agent home. A missing binary does
// not fail this: the agent reports it when detection runs or a turn uses it.
func Open(home string) (*Agents, error) {
	tools, err := NewToolServer()
	if err != nil {
		return nil, err
	}
	claude, err := NewClaude(Config{Home: filepath.Join(home, "claude"), Tools: tools},
		filepath.Join(home, "npm", "node_modules", ".bin", "claude-agent-acp"))
	if err != nil {
		_ = tools.Close()
		return nil, err
	}
	openCode, err := NewOpenCode(Config{Home: filepath.Join(home, "opencode"), Tools: tools}, "opencode")
	if err != nil {
		_ = claude.Close()
		_ = tools.Close()
		return nil, err
	}
	return &Agents{
		Claude: claude, OpenCode: openCode, Tools: tools,
		Catalog: NewCatalog(claude, openCode),
	}, nil
}

// Models is the runner's adapter map, keyed by provider.
func (a *Agents) Models() map[string]llm.Model {
	return map[string]llm.Model{
		string(llm.OpenCodeProvider): a.OpenCode,
		string(llm.ClaudeProvider):   a.Claude,
	}
}

// Close stops both agents and the tool server.
func (a *Agents) Close() error {
	var errs []error
	if a.Claude != nil {
		errs = append(errs, a.Claude.Close())
	}
	if a.OpenCode != nil {
		errs = append(errs, a.OpenCode.Close())
	}
	if a.Tools != nil {
		errs = append(errs, a.Tools.Close())
	}
	return errors.Join(errs...)
}

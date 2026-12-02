// Package character is the cast: the Character config, the rules every
// character must pass, and the live roster the app reads and adds to.
package character

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"squad/llm"
	"squad/runner"
	"squad/tools"
)

type Character struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	UI       json.RawMessage `json:"ui"` // look and stats; passed to the frontend as-is
	Persona  string          `json:"persona"`
	Provider string          `json:"provider"`
	Model    string          `json:"model"`
	Tools    []string        `json:"tools"`
	// Daily marks the agent that keeps the user's day: one thread per day,
	// check-ins, and the task, activity and reminder tools. Only agents shipped
	// in agents/ may set it, and at most one is in the roster at a time.
	Daily bool `json:"daily,omitempty"`
	// Coding marks a coder: it gets start_task and finish_task and works in a
	// project folder inside a sandbox. Only agents shipped in agents/ set it.
	Coding bool `json:"coding,omitempty"`
	// Context is this character's own memory stack: "memory" (default) means
	// profile.md plus its own core facts and pre-retrieval; "none" means none.
	// Memory is never shared between characters.
	Context string `json:"context"`
	// Discretion is how much the character shares about the user in a room,
	// 0-10. Nil means the default (5).
	Discretion *int `json:"discretion"`
}

// DefaultDiscretion applies when an agent does not set one.
const DefaultDiscretion = 5

// DiscretionOf returns the character's discretion, or the default.
func DiscretionOf(c Character) int {
	if c.Discretion == nil {
		return DefaultDiscretion
	}
	return *c.Discretion
}

// WebTools are the only tools that read the outside world. Personas get these
// plus MemoryTools (their own memory only); they never get the daily-domain
// tools. The daily agent may use them too; every character's turn loop refuses
// memory writes after a web read (D3).
var WebTools = []string{"web_search", "fetch_url"}

// MemoryTools write and read the calling character's own facts. Personas get
// them scoped to themselves by the store, never the assistant's.
var MemoryTools = []string{"remember", "forget", "recall"}

// CodingTools are a coder's own: starting a task and ending it.
var CodingTools = []string{"start_task", "finish_task"}

// ToAssistant maps a configured character to the turn runner's view.
// Every turn request (1:1, daily, room) goes through here so a new field is
// wired in one place.
func ToAssistant(c Character, provider, model string) runner.Character {
	return runner.Character{
		ID: c.ID, Name: c.Name, Provider: provider, Model: model, Persona: c.Persona,
		Tools: c.Tools, Context: c.Context, Daily: c.Daily, Coding: c.Coding,
		Discretion: DiscretionOf(c),
	}
}

// Validate keeps the roster honest: known tools, the personas that cannot
// write the user's day, at most one daily agent, a valid context setting, and
// a picker that includes the default model.
func Validate(list []Character, reg *tools.Registry) error {
	seen := map[string]bool{}
	daily := ""
	for _, c := range list {
		if c.ID == "" || c.Name == "" {
			return fmt.Errorf("character %q: id and name are required", c.ID)
		}
		if seen[c.ID] {
			return fmt.Errorf("character %q: duplicate id", c.ID)
		}
		seen[c.ID] = true
		if c.Daily {
			if daily != "" {
				return fmt.Errorf("character %q: %q already keeps the day; only one daily agent at a time", c.ID, daily)
			}
			daily = c.ID
		}
		for _, t := range c.Tools {
			if !reg.Has(t) {
				return fmt.Errorf("character %q: unknown tool %q", c.ID, t)
			}
			// Only coders start and finish coding tasks.
			if slices.Contains(CodingTools, t) {
				if !c.Coding {
					return fmt.Errorf("character %q: only coders get %q", c.ID, t)
				}
				continue
			}
			// Personas may read the web and keep their own memory; they never
			// get the daily-domain tools (that is the daily agent's job).
			if !c.Daily && !slices.Contains(WebTools, t) && !slices.Contains(MemoryTools, t) {
				return fmt.Errorf("character %q: personas get no domain tool %q", c.ID, t)
			}
		}
		switch c.Context {
		case "", "memory", "none":
		default:
			return fmt.Errorf("character %q: context must be memory or none, not %q", c.ID, c.Context)
		}
		if c.Discretion != nil && (*c.Discretion < 0 || *c.Discretion > 10) {
			return fmt.Errorf("character %q: discretion must be 0-10, not %d", c.ID, *c.Discretion)
		}
	}
	return nil
}

// Choice is how a provider+model pair appears in the picker: "claude/opus", or
// an OpenCode model id. A bare OpenCode model name from an earlier version
// gets the prefix, so stored values and shipped agents keep matching.
func Choice(provider, model string) string {
	if provider == "claude" {
		return "claude/" + model
	}
	return llm.NormalizeChoice(model)
}

// ResolveModel picks the model a turn runs on. A non-empty requested choice
// must be in available, else the request fails with "unknown model". The
// character's own model wins when available, then the caller's default (which
// runner.DefaultModel already resolved). An empty available — detection has
// not finished, or found nothing — accepts only the character's own model.
func ResolveModel(c Character, requested string, available []string, defaultModel string) (provider, model string, err error) {
	own := Choice(c.Provider, c.Model)
	choice := ""
	switch {
	case requested != "":
		choice = llm.NormalizeChoice(requested)
		if !slices.Contains(available, choice) && !(len(available) == 0 && choice == own) {
			return "", "", errors.New("unknown model")
		}
	case len(available) == 0:
		choice = own
	case slices.Contains(available, own):
		choice = own
	default:
		choice = llm.NormalizeChoice(defaultModel)
	}
	p, model := llm.SplitChoice(choice)
	return string(p), model, nil
}

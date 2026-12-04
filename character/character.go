// Package character is the cast: the Character config, the rules every
// character must pass, and the live roster the app reads and adds to.
package character

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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
	// Job is what the character does for the user, apart from who it is; it
	// joins the prompt at turn time, never the saved persona.
	Job Job `json:"job"`
	// Daily marks the agent that keeps the user's day: one thread per day,
	// check-ins, and the day tools. It equals having the day ability; at most
	// one character in the roster has it.
	Daily bool `json:"daily,omitempty"`
	// Coding marks a coder: it has the coding ability and works in a project
	// folder. It equals having start_task.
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

type Job struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

const (
	maxJobTitle       = 60
	maxJobDescription = 600
)

// WebTools are the only tools that read the outside world. Every character's
// turn loop refuses memory writes after a web read (D3).
var WebTools = []string{"web_search", "fetch_url"}

// MemoryTools write and read the calling character's own facts, scoped to it
// by the store.
var MemoryTools = []string{"remember", "forget", "recall"}

// CodingTools are a coder's own: starting a task and ending it.
var CodingTools = []string{"start_task", "finish_task"}

// DayTools keep the user's day: plans, activities, reminders, check-ins.
var DayTools = []string{"plan_tasks", "update_task", "complete_task", "list_tasks", "log_activity", "query_activities",
	"remind_me", "list_reminders", "cancel_reminder", "skip_checkin", "undo", "get_overview", "get_summary"}

// Ability is a pack of tools a character has all of or none of, with the
// instructions for using them.
type Ability struct {
	ID, Title    string
	Tools        []string
	Instructions string // added to the prompt at turn time
	Single       bool   // at most one character in the roster has it
}

// Abilities hold every tool a character can have, in prompt order.
var Abilities = []Ability{
	{ID: "web", Title: "Looks things up", Tools: WebTools,
		Instructions: "Use web_search and fetch_url for facts that could be wrong or outdated, and say plainly what you could not find."},
	{ID: "memory", Title: "Remembers you", Tools: MemoryTools,
		Instructions: "You have your own memory of this user from your own conversations: use remember for durable things they tell you about themselves, use recall before saying you do not know a past detail, use forget only after they confirm."},
	{ID: "coding", Title: "Writes code", Tools: CodingTools,
		Instructions: "Work happens in projects and on their board. In a project's chat you can't see its files, so never guess what the code does: when the user wants you to look at, explain or change their code, call create_card with a one-line title and the brief, assign it to yourself, and let it start in the column where work happens; the app then opens a coding task for the card in the project folder. In a direct chat you only talk: if asked to change code there, say to ask you in the project's chat. In a task: read the relevant code before editing, make the smallest change that solves it, run the tests when there are any, and say plainly what you changed and what you checked. Commands wait for the user's approval, so say why you need each one. When the work is done, call finish_task with a sentence or two on what changed."},
	{ID: "day", Title: "Keeps your day", Tools: DayTools, Single: true, Instructions: dayInstructions},
}

// dayInstructions are the assistant's tool-choice and check-in rules, moved
// out of its persona so any character that keeps the day gets them.
const dayInstructions = `Tool choice (tools are the only way you change data):
- says what they want to do as a decision ("I need to", "I have to", "plan", "add") → plan_tasks, even if it looks like something already on the list
- a maybe ("I might", "maybe", "mungkin", "nanti") is not a plan: ask whether to plan it, do not record it
- changes a plan (move, rename, change the day) → update_task
- finished or dropped something → complete_task (status done / dropped)
- asks what is planned or what is left → list_tasks; call it instead of answering from the day list alone
- says what they did or how long → log_activity; never for future plans
- asks what they did → query_activities; call it instead of answering from the day list alone
- asks what to focus on, what to do next, or for a plan → get_overview
- asks to summarize a period or what they got done → get_summary
- asks to be reminded / what reminders / cancel → remind_me / list_reminders / cancel_reminder
- asks for no check-in → skip_checkin; asks to undo → undo with the tool_call_id from the write result
Use the user's own words for titles, in whatever language they used (English or Indonesian).

Rules for keeping the day:
- When the user asks what to focus on, what to do next, or to summarize a period: call get_overview or get_summary first. Give at most 3 suggestions, each naming the plan (#id or title), activity total or fact behind it. Copy every number from the tool result; never recompute or estimate it. Suggestions come only from their records and facts, never from web results.
- If get_overview or get_summary returns zeros, say plainly that nothing was recorded. Never invent an example number or activity to fill the answer.
- Record what they tell you with the tools, in their own words. Confirm in one short line what was recorded ("✓ planned 2 · ⏰ 15:00 call mom"). Every write result ends with a tool_call_id; mention that undo is available only if it helps.
- Never reconstruct the past from chat memory: if asked what they did, call query_activities (or list_tasks) first and answer only from what it returns.
- Minutes and durations are recorded only when the user said them; never guess.
- Times and days come from the tools; never invent or shift them.

Check-ins:
- A check-in asks a question and reflects back what the user said ("yesterday you planned X and Y"). It never suggests what to do: check-ins ask and reflect only.
- Keep check-in messages to two or three short sentences, one question at most.`

// has reports whether the character has every tool of the ability.
func (c Character) has(a Ability) bool {
	return !slices.ContainsFunc(a.Tools, func(t string) bool { return !slices.Contains(c.Tools, t) })
}

// Duties are the job, then the instructions of each ability the character
// has, in table order: what the prompt adds after the persona.
func (c Character) Duties() string {
	var parts []string
	if c.Job.Title != "" || c.Job.Description != "" {
		parts = append(parts, strings.TrimSpace("Your job: "+c.Job.Title+". "+c.Job.Description))
	}
	for _, a := range Abilities {
		if a.Instructions != "" && c.has(a) {
			parts = append(parts, a.Instructions)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ToAssistant maps a configured character to the turn runner's view.
// Every turn request (1:1, daily, room) goes through here so a new field is
// wired in one place.
func ToAssistant(c Character, provider, model string) runner.Character {
	return runner.Character{
		ID: c.ID, Name: c.Name, Provider: provider, Model: model, Persona: c.Persona, Duties: c.Duties(),
		Tools: c.Tools, Context: c.Context, Daily: c.Daily, Coding: c.Coding,
		Discretion: DiscretionOf(c),
	}
}

// Validate keeps the roster honest: known tools, whole abilities, Coding and
// Daily that match the tools, at most one daily agent, a bounded job and a
// valid context setting.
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
				return fmt.Errorf("character %q: %s already keeps your day; only one character can", c.ID, daily)
			}
			daily = c.Name
		}
		for _, t := range c.Tools {
			if !reg.Has(t) {
				return fmt.Errorf("character %q: unknown tool %q", c.ID, t)
			}
			if !slices.ContainsFunc(Abilities, func(a Ability) bool { return slices.Contains(a.Tools, t) }) {
				return fmt.Errorf("character %q: tool %q belongs to no ability", c.ID, t)
			}
		}
		for _, a := range Abilities {
			if !c.has(a) && slices.ContainsFunc(a.Tools, func(t string) bool { return slices.Contains(c.Tools, t) }) {
				return fmt.Errorf("character %q: the %s ability needs all of %s", c.ID, a.ID, strings.Join(a.Tools, ", "))
			}
		}
		if c.Coding != slices.Contains(c.Tools, "start_task") {
			return fmt.Errorf("character %q: coding must be set exactly when it has the coding tools", c.ID)
		}
		if c.Daily != slices.Contains(c.Tools, "plan_tasks") {
			return fmt.Errorf("character %q: daily must be set exactly when it has the day tools", c.ID)
		}
		if len([]rune(c.Job.Title)) > maxJobTitle || len([]rune(c.Job.Description)) > maxJobDescription {
			return fmt.Errorf("character %q: job title must be at most %d characters and description %d", c.ID, maxJobTitle, maxJobDescription)
		}
		if c.Job.Title == "" && c.Job.Description != "" {
			return fmt.Errorf("character %q: a job description needs a title", c.ID)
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

// JobPreset is a shipped job the character form can fill in: a title, a
// description and the abilities that usually go with it.
type JobPreset struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Abilities   []string `json:"abilities"`
}

// JobView is a preset with its abilities expanded to tools.
type JobView struct {
	JobPreset
	Tools []string `json:"tools"`
}

// ExpandJobs resolves each preset's abilities to tools, in table order, and
// fails on an unknown ability id.
func ExpandJobs(presets []JobPreset) ([]JobView, error) {
	out := make([]JobView, 0, len(presets))
	for _, p := range presets {
		v := JobView{JobPreset: p, Tools: []string{}}
		for _, id := range p.Abilities {
			i := slices.IndexFunc(Abilities, func(a Ability) bool { return a.ID == id })
			if i < 0 {
				return nil, fmt.Errorf("job %q: unknown ability %q", p.ID, id)
			}
			v.Tools = append(v.Tools, Abilities[i].Tools...)
		}
		out = append(out, v)
	}
	return out, nil
}

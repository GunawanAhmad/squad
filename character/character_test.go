package character

import (
	"context"
	"encoding/json"
	"errors"
	"squad/coding"
	"squad/daily"
	"strings"
	"testing"
	"time"

	"squad/agents"
	"squad/runner"
	"squad/store"
	"squad/store/storetest"
	"squad/tools"
)

// loadAgents returns the shipped agents: built-in ones, then the starters.
func loadAgents(t *testing.T) (builtin, market []Character) {
	t.Helper()
	builtin, err := agents.Builtin[Character]()
	if err != nil {
		t.Fatal(err)
	}
	market, err = agents.Starters[Character]()
	if err != nil {
		t.Fatal(err)
	}
	return builtin, market
}

func TestShippedAgentsAreValid(t *testing.T) {
	builtin, market := loadAgents(t)
	// Everything together must still validate.
	if err := Validate(append(builtin, market...), allTools()); err != nil {
		t.Fatalf("agents/: %v", err)
	}
	for _, c := range builtin {
		if c.Daily {
			t.Fatalf("%s keeps the day but is built in; the daily agent is a starter", c.ID)
		}
	}
	var daily *Character
	for i := range market {
		if market[i].Daily {
			daily = &market[i]
		}
	}
	if daily == nil || daily.ID != "assistant" {
		t.Fatal("the starters must include the assistant as the daily agent (its stored data is keyed by that id)")
	}
	for _, c := range append(builtin, market...) {
		// A Claude model id names the Claude agent; without it the picker id would be opencode-go/claude-*.
		if strings.HasPrefix(c.Model, "claude-") && c.Provider != "claude" {
			t.Fatalf("%s: model %q needs provider claude", c.ID, c.Model)
		}
		if len(c.Tools) == 0 {
			t.Fatalf("%s has no tools", c.ID)
		}
	}
}

func TestCharactersConfigRejectsBadTools(t *testing.T) {
	base := func() []Character {
		return []Character{
			{ID: "assistant", Name: "A", Model: "m", Daily: true, Tools: DayTools},
			// Personas may read the web and keep their own memory.
			{ID: "ria", Name: "R", Model: "m", Context: "memory", Tools: []string{"web_search", "fetch_url", "remember", "forget", "recall"}},
		}
	}
	if err := Validate(base(), allTools()); err != nil {
		t.Fatalf("baseline should pass: %v", err)
	}

	cases := map[string]func([]Character){
		"persona domain tool": func(l []Character) { l[1].Tools = append(l[1].Tools, "plan_tasks") },
		"unknown tool":        func(l []Character) { l[1].Tools = []string{"nope"} },
		"tool in no ability":  func(l []Character) { l[1].Tools = append(l[1].Tools, "create_card") },
		"half an ability":     func(l []Character) { l[1].Tools = []string{"web_search"} },
		"half the day":        func(l []Character) { l[0].Tools = DayTools[:len(DayTools)-1] },
		"daily without day":   func(l []Character) { l[0].Tools = nil },
		"day without daily":   func(l []Character) { l[1].Tools = append(l[1].Tools, DayTools...) },
		"long job title":      func(l []Character) { l[1].Job.Title = strings.Repeat("j", 61) },
		"long job":            func(l []Character) { l[1].Job = Job{Title: "Researcher", Description: strings.Repeat("d", 601)} },
		"job without title":   func(l []Character) { l[1].Job.Description = "Looks things up." },
		"bad context":         func(l []Character) { l[1].Context = "everything" },
		"old profile context": func(l []Character) { l[1].Context = "profile" },
		"duplicate id":        func(l []Character) { l[1].ID = "assistant" },
		"two daily agents":    func(l []Character) { l[1].Daily = true },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			list := base()
			mutate(list)
			err := Validate(list, allTools())
			if err == nil {
				t.Fatal("expected an error")
			}
			if name == "unknown tool" && !strings.Contains(err.Error(), "unknown tool") {
				t.Fatalf("error: %v", err)
			}
		})
	}
}

func TestAssistantPersonaFitsBudget(t *testing.T) {
	_, market := loadAgents(t)
	var a Character
	for _, c := range market {
		if c.ID == "assistant" {
			a = c
		}
	}
	if a.ID == "" {
		t.Fatal("no assistant character")
	}
	loc, err := time.LoadLocation("Asia/Makassar")
	if err != nil {
		t.Fatal(err)
	}
	cctx := runner.BuildContext(runner.ContextInput{
		Character: ToAssistant(a, "", ""),
		Window:    10,
		Now:       time.Date(2026, 12, 1, 9, 0, 0, 0, loc),
		Settings:  runner.Settings{TZ: "Asia/Makassar", Loc: loc, DayStartsAt: 4 * time.Hour},
	})
	if len(cctx.Truncated) > 0 {
		t.Fatalf("assistant prompt is truncated (%v): persona %d chars, duties %d", cctx.Truncated, len(a.Persona), len(a.Duties()))
	}
	// The tool-choice rules moved from the persona to the day ability: the
	// prompt carries them exactly once, and the persona names no day tool.
	// So do the check-in rules; the web and memory rules come once, from
	// their abilities.
	for _, rule := range []string{"Tool choice (", "→ plan_tasks", "call get_overview or get_summary first", "call query_activities (or list_tasks) first",
		"one question at most", "check-ins ask and reflect only", "Use web_search and fetch_url", "use recall before saying"} {
		if n := strings.Count(cctx.System, rule); n != 1 {
			t.Fatalf("prompt has %q %d times, want once", rule, n)
		}
	}
	for _, tool := range append([]string{"web_search", "fetch_url", "recall"}, DayTools...) {
		if strings.Contains(a.Persona, tool) {
			t.Fatalf("persona still names the tool %s: its ability says how to use it", tool)
		}
	}
	if strings.Contains(a.Persona, "check-in") {
		t.Fatal("check-in rules belong to the day ability, not the persona")
	}
	if a.Job.Title != "Personal assistant" {
		t.Fatalf("assistant job: %+v", a.Job)
	}
}

func TestCustomCharacterKeepsTheDay(t *testing.T) {
	ctx := context.Background()
	r := NewRoster([]Character{{ID: "ria", Name: "Ria", Model: "m"}}, allTools())
	pip := Character{ID: "pip", Name: "Pip", Model: "m", Daily: true, Tools: DayTools}
	if err := r.Add(ctx, pip); err != nil {
		t.Fatalf("a custom character with the day ability: %v", err)
	}
	if c, ok := r.Daily(); !ok || c.ID != "pip" {
		t.Fatalf("daily: %+v %v", c, ok)
	}
	err := r.Add(ctx, Character{ID: "mo", Name: "Mo", Model: "m", Daily: true, Tools: DayTools})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Pip") {
		t.Fatalf("a second keeper must be refused naming the first: %v", err)
	}
	// Pip hands the day back; then another can take it by an edit.
	pip.Daily, pip.Tools = false, nil
	if err := r.Update(ctx, pip); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(ctx, Character{ID: "mo", Name: "Mo", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Update(ctx, Character{ID: "mo", Name: "Mo", Model: "m", Daily: true, Tools: DayTools}); err != nil {
		t.Fatalf("taking the day by an edit: %v", err)
	}
}

func TestMemoryEnabledFollowsContext(t *testing.T) {
	enabled := NewRoster([]Character{
		{ID: "assistant", Context: "memory"},
		{ID: "ria"}, // empty means the default, memory
		{ID: "mute", Context: "none"},
	}, allTools()).MemoryEnabled
	for id, want := range map[string]bool{"assistant": true, "ria": true, "mute": false, "removed": false} {
		if got := enabled(id); got != want {
			t.Fatalf("memoryEnabled(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestValidateDiscretion(t *testing.T) {
	n := func(v int) *int { return &v }
	cases := []struct {
		name string
		d    *int
		ok   bool
	}{
		{"unset defaults to 5", nil, true},
		{"zero", n(0), true},
		{"ten", n(10), true},
		{"eleven", n(11), false},
		{"negative", n(-1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			list := []Character{{ID: "assistant", Name: "A", Model: "m", Daily: true, Tools: DayTools, Discretion: tc.d}}
			err := Validate(list, allTools())
			if tc.ok && err != nil {
				t.Fatalf("want ok, got %v", err)
			}
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), "discretion")) {
				t.Fatalf("want a discretion error, got %v", err)
			}
		})
	}
	if got := DiscretionOf(Character{}); got != 5 {
		t.Fatalf("default discretion = %d, want 5", got)
	}
}

func TestOneDayKeeperAtATime(t *testing.T) {
	ctx := context.Background()
	daily := Character{ID: "assistant", Name: "Assistant", Model: "m", Daily: true, Tools: DayTools}
	r := NewRoster([]Character{{ID: "ria", Name: "Ria", Model: "m"}, daily}, allTools())
	// One keeper at a time: the error names the one who has it.
	err := r.Add(ctx, Character{ID: "pip", Name: "Pip", Model: "m", Daily: true, Tools: DayTools})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Assistant") {
		t.Fatalf("second daily: %v", err)
	}
}

// allTools is the registry main.go builds: shared tools plus the daily ones.
func allTools() *tools.Registry {
	r := tools.New()
	daily.Register(r)
	coding.Register(r)
	return r
}

func TestResolveModel(t *testing.T) {
	socrates := Character{Provider: "", Model: "deepseek-v4.1-flash"}
	ria := Character{Provider: "claude", Model: "opus"}
	avail := []string{"claude/opus", "opencode-go/deepseek-v4.1-flash", "openrouter/x"}
	const def = "claude/opus"
	cases := []struct {
		name      string
		c         Character
		requested string
		available []string
		def       string
		provider  string
		model     string
		wantErr   bool
	}{
		{"own bare model matches the catalog", socrates, "", avail, def, "opencode", "opencode-go/deepseek-v4.1-flash", false},
		{"a requested provider id", socrates, "openrouter/x", avail, def, "opencode", "openrouter/x", false},
		{"an old saved bare value", socrates, "deepseek-v4.1-flash", avail, def, "opencode", "opencode-go/deepseek-v4.1-flash", false},
		{"a requested model outside the catalog", socrates, "nope/x", avail, def, "", "", true},
		{"own model gone falls back to the default", socrates, "", []string{"openrouter/x"}, "openrouter/x", "opencode", "openrouter/x", false},
		{"an empty catalog uses the own model", socrates, "", nil, "", "opencode", "opencode-go/deepseek-v4.1-flash", false},
		{"an empty catalog rejects a choice", socrates, "openrouter/x", nil, "", "", "", true},
		{"claude character falls back", ria, "", []string{"openrouter/x"}, "openrouter/x", "opencode", "openrouter/x", false},
		{"own claude model is kept", ria, "claude/opus", avail, def, "claude", "opus", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, model, err := ResolveModel(tc.c, tc.requested, tc.available, tc.def)
			if tc.wantErr {
				if err == nil || err.Error() != "unknown model" {
					t.Fatalf("err = %v, want unknown model", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if provider != tc.provider || model != tc.model {
				t.Fatalf("got (%q, %q), want (%q, %q)", provider, model, tc.provider, tc.model)
			}
		})
	}
}

func TestValidateCodingFollowsTools(t *testing.T) {
	reg := allTools()
	cases := map[string]struct {
		c  Character
		ok bool
	}{
		"coder":                {Character{Coding: true, Tools: []string{"start_task", "finish_task", "remember", "recall", "forget"}}, true},
		"coding without tools": {Character{Coding: true, Tools: []string{"web_search", "fetch_url"}}, false},
		"tools without coding": {Character{Tools: []string{"start_task", "finish_task"}}, false},
		"start_task alone":     {Character{Coding: true, Tools: []string{"start_task"}}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.c.ID, tc.c.Name, tc.c.Model = "dev", "Dev", "m"
			err := Validate([]Character{tc.c}, reg)
			if tc.ok != (err == nil) {
				t.Fatalf("ok=%v, err=%v", tc.ok, err)
			}
		})
	}
}

func TestDutiesAreJobThenAbilities(t *testing.T) {
	c := Character{
		Job:   Job{Title: "Developer", Description: "Writes code."},
		Tools: []string{"start_task", "finish_task", "recall", "forget", "remember"},
	}
	ab := func(id string) string {
		for _, a := range Abilities {
			if a.ID == id {
				return a.Instructions
			}
		}
		t.Fatalf("no ability %q", id)
		return ""
	}
	want := "Your job: Developer. Writes code.\n\n" + ab("memory") + "\n\n" + ab("coding")
	if got := c.Duties(); got != want {
		t.Fatalf("duties:\n%s\nwant:\n%s", got, want)
	}
	if got := (Character{Tools: []string{"web_search"}}).Duties(); got != "" {
		t.Fatalf("half an ability and no job gives no duties, got %q", got)
	}
	if !strings.HasPrefix(ab("memory"), "You have your own memory of this user") || !strings.HasPrefix(ab("day"), "Tool choice (") {
		t.Fatalf("instructions: memory %q, day %q", ab("memory"), ab("day"))
	}
	if got := ToAssistant(c, "opencode", "m").Duties; got != want {
		t.Fatalf("ToAssistant duties: %q", got)
	}
}

func TestToAssistantCarriesCoding(t *testing.T) {
	if !ToAssistant(Character{ID: "dev", Coding: true}, "opencode", "m").Coding {
		t.Fatal("ToAssistant dropped Coding")
	}
}

// Characters saved before abilities carry the memory paragraph in their
// persona; Load strips it once, so the prompt has it only from duties.
func TestLoadStripsOldMemoryParagraph(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	old := "You are Mara.\n\nYou have your own memory of this user from your own conversations: use remember for durable things they tell you about themselves, use recall before saying you do not know a past detail, use forget only after they confirm."
	spec, _ := json.Marshal(Character{ID: "mara", Name: "Mara", Model: "m", Persona: old, Context: "memory",
		Tools: []string{"web_search", "fetch_url", "remember", "recall", "forget"}})
	if err := db.AddCharacter(ctx, "mara", spec); err != nil {
		t.Fatal(err)
	}
	r, err := Load(ctx, nil, allTools(), db)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := r.Get("mara")
	if !ok || c.Persona != "You are Mara." {
		t.Fatalf("persona after load: %q (ok %v)", c.Persona, ok)
	}
	specs, err := db.Characters(ctx)
	if err != nil || len(specs) != 1 || strings.Contains(string(specs[0]), "your own memory") {
		t.Fatalf("not re-saved: %s %v", specs, err)
	}
	system := runner.BuildContext(runner.ContextInput{Character: ToAssistant(c, "opencode", "m"), Window: 1}).System
	if n := strings.Count(system, "You have your own memory of this user"); n != 1 {
		t.Fatalf("memory instructions appear %d times:\n%s", n, system)
	}
}

// Older characters could pick single tools; Load completes a partial web or
// memory ability instead of dropping the character, and strips the paragraph
// that was built from the tools it was saved with.
func TestLoadCompletesPartialAbility(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	old := "You are Mara.\n\nYou have your own memory of this user from your own conversations: use remember for durable things they tell you about themselves."
	spec, _ := json.Marshal(Character{ID: "mara", Name: "Mara", Model: "m", Persona: old, Context: "memory",
		Tools: []string{"remember", "web_search"}})
	if err := db.AddCharacter(ctx, "mara", spec); err != nil {
		t.Fatal(err)
	}
	r, err := Load(ctx, nil, allTools(), db)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := r.Get("mara")
	if !ok {
		t.Fatal("a character with a partial ability was dropped")
	}
	if c.Persona != "You are Mara." || strings.Join(c.Tools, ",") != "remember,web_search,fetch_url,forget,recall" {
		t.Fatalf("after load: persona %q tools %v", c.Persona, c.Tools)
	}
	specs, err := db.Characters(ctx)
	if err != nil || len(specs) != 1 || !strings.Contains(string(specs[0]), `"fetch_url"`) || strings.Contains(string(specs[0]), "your own memory") {
		t.Fatalf("not re-saved: %s %v", specs, err)
	}
}

func TestExpandJobsRejectsUnknownAbility(t *testing.T) {
	if _, err := ExpandJobs([]JobPreset{{ID: "x", Abilities: []string{"flying"}}}); err == nil {
		t.Fatal("unknown ability accepted")
	}
}

func TestSeedStarters(t *testing.T) {
	ctx := context.Background()
	_, starters := loadAgents(t)
	ids := func(r *Roster) string {
		var out []string
		for _, c := range r.All() {
			if r.Custom(c.ID) {
				out = append(out, c.ID)
			}
		}
		return strings.Join(out, ",")
	}

	t.Run("an installed assistant becomes a custom character with its chats", func(t *testing.T) {
		db := storetest.New(t)
		if _, err := db.CreateConversation(ctx, store.Conversation{ID: "c1", CharacterID: "assistant"}); err != nil {
			t.Fatal(err)
		}
		if err := SeedStarters(ctx, starters, db); err != nil {
			t.Fatal(err)
		}
		r, err := Load(ctx, nil, allTools(), db)
		if err != nil {
			t.Fatal(err)
		}
		if c, ok := r.Get("assistant"); !ok || !r.Custom("assistant") || !c.Daily {
			t.Fatalf("assistant after seeding: %+v %v", c, ok)
		}
		convs, err := db.ListConversations(ctx, "assistant", 10)
		if err != nil || len(convs) != 1 || convs[0].ID != "c1" {
			t.Fatalf("conversations: %+v %v", convs, err)
		}
	})

	t.Run("a database with other characters and nothing installed still gets both", func(t *testing.T) {
		db := storetest.New(t)
		spec, _ := json.Marshal(Character{ID: "mara", Name: "Mara", Model: "m", Tools: []string{"web_search", "fetch_url"}})
		if err := db.AddCharacter(ctx, "mara", spec); err != nil {
			t.Fatal(err)
		}
		if err := SeedStarters(ctx, starters, db); err != nil {
			t.Fatal(err)
		}
		r, err := Load(ctx, nil, allTools(), db)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(r); got != "mara,assistant,dev" {
			t.Fatalf("custom characters: %s", got)
		}
	})

	t.Run("a second run does nothing, so a deleted starter stays deleted", func(t *testing.T) {
		db := storetest.New(t)
		if err := SeedStarters(ctx, starters, db); err != nil {
			t.Fatal(err)
		}
		r, err := Load(ctx, nil, allTools(), db)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Remove(ctx, "dev"); err != nil {
			t.Fatal(err)
		}
		if err := SeedStarters(ctx, starters, db); err != nil {
			t.Fatal(err)
		}
		r, err = Load(ctx, nil, allTools(), db)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(r); got != "assistant" {
			t.Fatalf("after a second run: %s", got)
		}
	})

	t.Run("an existing character with a starter's id is left alone", func(t *testing.T) {
		db := storetest.New(t)
		spec, _ := json.Marshal(Character{ID: "dev", Name: "Mine", Model: "m", Tools: []string{"web_search", "fetch_url"}})
		if err := db.AddCharacter(ctx, "dev", spec); err != nil {
			t.Fatal(err)
		}
		if err := SeedStarters(ctx, starters, db); err != nil {
			t.Fatal(err)
		}
		r, err := Load(ctx, nil, allTools(), db)
		if err != nil {
			t.Fatal(err)
		}
		if c, _ := r.Get("dev"); c.Name != "Mine" {
			t.Fatalf("dev was overwritten: %+v", c)
		}
	})
}

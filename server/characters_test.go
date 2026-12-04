package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"squad/daily"
	"strings"
	"testing"

	"squad/character"
	"squad/coding"
	"squad/llm"
	"squad/llm/acp"
	"squad/runner"
	"squad/store"
	"squad/tools"
)

// characterServer has a jobs model (which drafts), an assistant and a scripted model.
func characterServer(t *testing.T, steps ...llm.FakeStep) (*Server, *[]character.Character) {
	t.Helper()
	fake := llm.NewFake(steps...)
	catalog := acp.NewCatalog(fixedDetector{name: "claude", models: []acp.ModelInfo{
		{ID: "opencode-go/fast", Agent: "opencode"},
		{ID: "claude/opus", Agent: "claude"},
	}})
	catalog.Refresh(context.Background())
	turns := runner.New(runner.Config{
		Store: newMemStore(), Tools: allTools(),
		Models:    map[string]llm.Model{string(llm.OpenCodeProvider): fake},
		Available: func() []string { return catalog.Snapshot().IDs() },
	})
	r := character.NewRoster([]character.Character{
		{ID: "assistant", Name: "Assistant", Model: "fast", Tools: character.DayTools, Daily: true},
		{ID: "pip", Name: "Pip", Model: "fast"},
	}, allTools())
	var saved []character.Character
	r.Save = func(_ context.Context, c character.Character) error { saved = append(saved, c); return nil }
	return &Server{roster: r, runner: turns, db: newMemStore(), catalog: catalog}, &saved
}

func TestDraftCharacterClampsModelOutput(t *testing.T) {
	s, _ := characterServer(t, llm.FakeStep{Text: "```json\n" + `{"name":" Mara ","tagline":"Sails.","persona":"You are Mara.",
		"job":{"title":"  ","description":"Runs the ship."},
		"accentColor":"red","stats":[{"label":"Grit","value":14},{"label":"Discretion","value":2}],
		"discretion":12,
		"avatar":{"hair":"variant12","eyes":"red\"/><x>","tail":"long"}}` + "\n```"})
	w := doJSON(t, s.handler(), "POST", "/api/characters/draft", `{"description":"an old sea captain","tools":["web_search","fetch_url"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("draft: %d %s", w.Code, w.Body)
	}
	var d charDraft
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Name != "Mara" || d.AccentColor != defaultAccent || d.Discretion != 10 || d.Job != (character.Job{}) {
		t.Fatalf("draft not normalized: %+v", d)
	}
	if len(d.Stats) != 1 || d.Stats[0] != (charStat{"Grit", 10}) {
		t.Fatalf("stats: %+v (Discretion must come from the field, values 0-10)", d.Stats)
	}
	if len(d.Avatar) != 1 || d.Avatar["hair"] != "variant12" {
		t.Fatalf("avatar: only known parts with plain values survive: %+v", d.Avatar)
	}
	if strings.Join(d.Tools, ",") != "web_search,fetch_url" || d.Model != "opencode-go/fast" {
		t.Fatalf("tools come from the request, the model from the catalog: %v %q", d.Tools, d.Model)
	}
}

func TestDraftCharacterKeepsGeneratedJob(t *testing.T) {
	s, _ := characterServer(t, llm.FakeStep{Text: `{"name":"Sarah","persona":"You are Sarah.","job":{"title":" Personal assistant ","description":"Keeps the user's day in order."}}`})
	w := doJSON(t, s.handler(), "POST", "/api/characters/draft", `{"description":"sarah, my personal assistant","tools":[]}`)
	var d charDraft
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || w.Code != http.StatusOK {
		t.Fatalf("draft: %d %s", w.Code, w.Body)
	}
	if d.Job != (character.Job{Title: "Personal assistant", Description: "Keeps the user's day in order."}) {
		t.Fatalf("job: %+v", d.Job)
	}
}

func TestDraftCharacterRefusesDailyTools(t *testing.T) {
	s, _ := characterServer(t)
	w := doJSON(t, s.handler(), "POST", "/api/characters/draft", `{"description":"x","tools":["plan_tasks"]}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
}

func TestCreateCharacterFillsServerFields(t *testing.T) {
	s, saved := characterServer(t)
	h := s.handler()
	body := `{"name":"Pip","persona":"You are another Pip.","discretion":3,"tools":["web_search","fetch_url","remember","recall","forget"],"model":"claude/opus","stats":[{"label":"Wit","value":7}]}`
	w := doJSON(t, h, "POST", "/api/characters", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if len(*saved) != 1 {
		t.Fatalf("saved %d characters", len(*saved))
	}
	c := (*saved)[0]
	if c.ID != "pip-2" || c.Provider != "claude" || c.Model != "opus" || c.Context != "memory" || character.DiscretionOf(c) != 3 {
		t.Fatalf("server fields: %+v", c)
	}
	if c.Persona != "You are another Pip." || c.Coding {
		t.Fatalf("ability instructions join at turn time, not in the saved persona: %q (coding %v)", c.Persona, c.Coding)
	}
	if !strings.Contains(string(c.UI), `{"label":"Discretion","value":3}`) || !strings.Contains(string(c.UI), `"avatar":null`) {
		t.Fatalf("ui stats: %s", c.UI)
	}
	if _, ok := s.roster.Get("pip-2"); !ok {
		t.Fatal("new character is not in the roster")
	}
	if w := doJSON(t, h, "GET", "/api/characters", ""); !strings.Contains(w.Body.String(), `"id":"pip-2"`) {
		t.Fatalf("list: %s", w.Body)
	}
}

func TestCreateCharacterRejects(t *testing.T) {
	cases := map[string]string{
		"daily tool":     `{"name":"X","persona":"p","tools":["plan_tasks"]}`,
		"second keeper":  `{"name":"X","persona":"p","tools":["plan_tasks","update_task","complete_task","list_tasks","log_activity","query_activities","remind_me","list_reminders","cancel_reminder","skip_checkin","undo","get_overview","get_summary"]}`,
		"half coding":    `{"name":"X","persona":"p","tools":["start_task"]}`,
		"half memory":    `{"name":"X","persona":"p","tools":["remember"]}`,
		"twice":          `{"name":"X","persona":"p","tools":["web_search","fetch_url","web_search"]}`,
		"long job":       `{"name":"X","persona":"p","job":{"title":"` + strings.Repeat("j", 61) + `"}}`,
		"no persona":     `{"name":"X","persona":"  "}`,
		"no name":        `{"name":"","persona":"p"}`,
		"bad discretion": `{"name":"X","persona":"p","discretion":11}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			s, saved := characterServer(t)
			if w := doJSON(t, s.handler(), "POST", "/api/characters", body); w.Code != http.StatusBadRequest {
				t.Fatalf("status %d %s", w.Code, w.Body)
			}
			if len(*saved) != 0 {
				t.Fatal("a rejected character was saved")
			}
		})
	}
}

func TestCreateCharacterNeverTakesReservedIDs(t *testing.T) {
	s, _ := characterServer(t)
	for name, want := range map[string]string{"Me": "me-2", "Assistant": "assistant-2", "!!!": "character", "Models": "models-2"} {
		if got := s.freeID(name); got != want {
			t.Fatalf("freeID(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestCreateCharacterSaveFailureKeepsRosterUnchanged(t *testing.T) {
	s, _ := characterServer(t)
	s.roster.Save = func(context.Context, character.Character) error { return errors.New("db down") }
	w := doJSON(t, s.handler(), "POST", "/api/characters", `{"name":"Zed","persona":"p"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if _, ok := s.roster.Get("zed"); ok {
		t.Fatal("unsaved character joined the roster")
	}
}

func TestEditAndDeleteCustomCharacter(t *testing.T) {
	s, _ := characterServer(t)
	h := s.handler()
	w := doJSON(t, h, "POST", "/api/characters", `{"name":"Mara","persona":"You are Mara.","tools":["remember","recall","forget"],"discretion":3,"accentColor":"#e8b44a"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}

	// Shipped agents come from agents/ and stay read-only.
	for _, req := range [][2]string{{"GET", "/api/characters/pip/draft"}, {"PATCH", "/api/characters/pip"}, {"DELETE", "/api/characters/pip"}} {
		if w := doJSON(t, h, req[0], req[1], `{}`); w.Code != http.StatusForbidden {
			t.Fatalf("%s %s: %d", req[0], req[1], w.Code)
		}
	}

	// The edit form gets the persona back without the memory paragraph the server adds.
	w = doJSON(t, h, "GET", "/api/characters/mara/draft", "")
	var d charDraft
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Persona != "You are Mara." || d.Discretion != 3 || d.AccentColor != "#e8b44a" {
		t.Fatalf("draft: %d %+v %v", w.Code, d, err)
	}
	d.Name, d.Discretion = "Mara II", 8
	body, _ := json.Marshal(d)
	if w := doJSON(t, h, "PATCH", "/api/characters/mara", string(body)); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	c, _ := s.roster.Get("mara")
	if c.Name != "Mara II" || character.DiscretionOf(c) != 8 || c.Persona != "You are Mara." {
		t.Fatalf("updated: %+v", c)
	}

	// A character in a room can't be deleted out from under it.
	if _, err := s.db.CreateRoom(context.Background(), "office", store.RoomSocial, []string{"mara", "pip"}); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(t, h, "DELETE", "/api/characters/mara", ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "office") {
		t.Fatalf("delete while in a room: %d %s", w.Code, w.Body)
	}
	rooms, _ := s.db.ListRooms(context.Background(), "")
	_ = s.db.DeleteRoom(context.Background(), rooms[0].ID)
	if w := doJSON(t, h, "DELETE", "/api/characters/mara", ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if _, ok := s.roster.Get("mara"); ok {
		t.Fatal("still in the roster")
	}
	// The id is retired: a new Mara gets a fresh id and none of the old memory.
	w = doJSON(t, h, "POST", "/api/characters", `{"name":"Mara","persona":"You are Mara."}`)
	var made struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil || made.ID != "mara-2" {
		t.Fatalf("recreate: %d %s", w.Code, w.Body)
	}
}

// allTools is the registry main.go builds: shared tools plus the daily ones.
func allTools() *tools.Registry {
	r := tools.New()
	daily.Register(r)
	coding.Register(r)
	return r
}

// A coder made in the app: its job and ability instructions reach the prompt
// once, after the persona, and an edit through the form keeps it that way.
func TestCoderJobAndDutiesInPrompt(t *testing.T) {
	s, saved := characterServer(t)
	h := s.handler()
	w := doJSON(t, h, "POST", "/api/characters", `{"name":"Kit","persona":"You are Kit.","job":{"title":" Developer ","description":"Writes code."},"tools":["remember","recall","forget","start_task","finish_task"]}`)
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"job":{"title":"Developer","description":"Writes code."}`) {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if c := (*saved)[0]; !c.Coding || c.Persona != "You are Kit." {
		t.Fatalf("saved: coding %v persona %q", c.Coding, c.Persona)
	}
	check := func(when string) {
		t.Helper()
		c, _ := s.roster.Get("kit")
		system := runner.BuildContext(runner.ContextInput{Character: character.ToAssistant(c, "opencode", "m"), Window: 1}).System
		for _, want := range []string{"Your job: Developer. Writes code.", "You have your own memory of this user", "create_card"} {
			if n := strings.Count(system, want); n != 1 {
				t.Fatalf("%s: %q appears %d times:\n%s", when, want, n, system)
			}
		}
		if !strings.HasPrefix(system, "You are Kit.\n\nYour job:") {
			t.Fatalf("%s: duties must follow the persona:\n%s", when, system)
		}
	}
	check("after create")

	w = doJSON(t, h, "GET", "/api/characters/kit/draft", "")
	var d charDraft
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Job.Title != "Developer" {
		t.Fatalf("draft: %d %s", w.Code, w.Body)
	}
	body, _ := json.Marshal(d)
	if w := doJSON(t, h, "PATCH", "/api/characters/kit", string(body)); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	check("after edit")
}

func TestCreateCharacterKeepsTheDay(t *testing.T) {
	s, saved := characterServer(t)
	s.roster = character.NewRoster([]character.Character{{ID: "pip", Name: "Pip", Model: "fast"}}, allTools())
	s.roster.Save = func(_ context.Context, c character.Character) error { *saved = append(*saved, c); return nil }
	day := `["` + strings.Join(character.DayTools, `","`) + `"]`
	w := doJSON(t, s.handler(), "POST", "/api/characters", `{"name":"Mara","persona":"You are Mara.","tools":`+day+`}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if len(*saved) != 1 || !(*saved)[0].Daily {
		t.Fatalf("saved: %+v", *saved)
	}
	w = doJSON(t, s.handler(), "POST", "/api/characters", `{"name":"Lu","persona":"You are Lu.","tools":`+day+`}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Mara") {
		t.Fatalf("a second keeper must be refused naming the first: %d %s", w.Code, w.Body)
	}
}

// A character on a Claude model must round-trip through the edit form: the
// draft carries the picker id, so saving it unchanged is not "unknown model".
func TestEditClaudeCharacterKeepsItsModel(t *testing.T) {
	catalog := acp.NewCatalog(fixedDetector{name: "claude", models: []acp.ModelInfo{
		{ID: "claude/claude-haiku-5-5", Agent: "claude"},
	}})
	catalog.Refresh(context.Background())
	r := character.NewRoster(nil, allTools())
	r.Save = func(context.Context, character.Character) error { return nil }
	if err := r.Add(context.Background(), character.Character{
		ID: "sarah", Name: "Sarah", Provider: "claude", Model: "claude-haiku-5-5", Persona: "You are Sarah.", UI: json.RawMessage(`{"avatar":{}}`),
		Tools: []string{"remember", "recall", "forget"}, Context: "memory",
	}); err != nil {
		t.Fatal(err)
	}
	h := (&Server{roster: r, db: newMemStore(), catalog: catalog}).handler()
	w := doJSON(t, h, "GET", "/api/characters/sarah/draft", "")
	var d charDraft
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Model != "claude/claude-haiku-5-5" {
		t.Fatalf("draft: %d %+v %v", w.Code, d, err)
	}
	body, _ := json.Marshal(d)
	if w := doJSON(t, h, "PATCH", "/api/characters/sarah", string(body)); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
}

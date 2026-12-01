package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"squad/character"
	"squad/llm"
	"squad/llm/acp"
	"squad/runner"
	"squad/store"
	"squad/store/storetest"
)

// modelsServer has a catalog over the given detectors, refreshed once, and a
// runner whose adapters never make a call.
func modelsServer(t *testing.T, dets ...acp.Detector) (*Server, *store.Store) {
	t.Helper()
	db := storetest.New(t)
	catalog := acp.NewCatalog(dets...)
	catalog.Refresh(context.Background())
	fake := llm.NewFake()
	turns := runner.New(runner.Config{
		Store: db, Tools: allTools(),
		Models: map[string]llm.Model{
			string(llm.OpenCodeProvider): fake,
			string(llm.ClaudeProvider):   fake,
		},
		Available: func() []string { return catalog.Snapshot().IDs() },
	})
	roster := character.NewRoster([]character.Character{
		{ID: "socrates", Name: "Socrates", Provider: "", Model: "deepseek-v4.1-flash"},
	}, allTools())
	return &Server{
		roster: roster, db: db, records: db, runner: turns, catalog: catalog,
		memoryDir: t.TempDir(),
	}, db
}

func claudeAndOpenRouter() (acp.Detector, acp.Detector) {
	return fixedDetector{name: "claude", models: []acp.ModelInfo{
			{ID: "claude/opus", Name: "Opus", Agent: "claude"},
		}},
		fixedDetector{name: "opencode", models: []acp.ModelInfo{
			{ID: "openrouter/x", Name: "X", Agent: "opencode"},
		}}
}

type modelsBody struct {
	Agents []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
		SignIn string `json:"signIn"`
	} `json:"agents"`
	Models []struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Agent string `json:"agent"`
	} `json:"models"`
	DefaultModel string `json:"defaultModel"`
	JobsModel    string `json:"jobsModel"`
	DetectedAt   string `json:"detectedAt"`
}

func getModels(t *testing.T, s *Server, method, path string) modelsBody {
	t.Helper()
	w := doJSON(t, s.handler(), method, path, "")
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	var body modelsBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return body
}

func TestGetModels(t *testing.T) {
	claude, openCode := claudeAndOpenRouter()
	s, _ := modelsServer(t, claude, openCode)

	body := getModels(t, s, "GET", "/api/models")
	if len(body.Agents) != 2 || body.Agents[0].Name != "claude" || body.Agents[1].Name != "opencode" {
		t.Fatalf("agents = %+v", body.Agents)
	}
	if body.Agents[0].Status != "ok" {
		t.Fatalf("agent status = %+v", body.Agents[0])
	}
	if len(body.Models) != 2 || body.Models[0].ID != "claude/opus" || body.Models[1].ID != "openrouter/x" {
		t.Fatalf("models = %+v", body.Models)
	}
	if body.Models[0].Name != "Opus" || body.Models[0].Agent != "claude" {
		t.Fatalf("model details = %+v", body.Models[0])
	}
	if body.DefaultModel != "claude/opus" {
		t.Fatalf("default model = %q, want the first detected model", body.DefaultModel)
	}
	if body.DetectedAt == "" {
		t.Fatal("detectedAt is empty after a detection run")
	}
	if _, err := time.Parse(time.RFC3339, body.DetectedAt); err != nil {
		t.Fatalf("detectedAt = %q: %v", body.DetectedAt, err)
	}
}

func TestGetModelsDefaultGone(t *testing.T) {
	claude, openCode := claudeAndOpenRouter()
	s, db := modelsServer(t, claude, openCode)
	if err := db.SetSettings(context.Background(), map[string]string{
		runner.SettingDefaultModel: "gone/y",
	}); err != nil {
		t.Fatal(err)
	}
	if body := getModels(t, s, "GET", "/api/models"); body.DefaultModel != "claude/opus" {
		t.Fatalf("default model = %q, want the first available one", body.DefaultModel)
	}
}

// changingDetector offers another model on the second detection.
type changingDetector struct {
	mu    sync.Mutex
	calls int
}

func (d *changingDetector) Name() string { return "claude" }

func (d *changingDetector) Detect(context.Context) (acp.AgentStatus, []acp.ModelInfo) {
	d.mu.Lock()
	d.calls++
	n := d.calls
	d.mu.Unlock()
	id := "claude/opus"
	if n > 1 {
		id = "claude/sonnet"
	}
	return acp.AgentStatus{Agent: "claude", Status: "ok"}, []acp.ModelInfo{{ID: id, Name: id, Agent: "claude"}}
}

func TestRefreshModels(t *testing.T) {
	s, _ := modelsServer(t, &changingDetector{})
	if body := getModels(t, s, "GET", "/api/models"); len(body.Models) != 1 || body.Models[0].ID != "claude/opus" {
		t.Fatalf("before refresh: %+v", body.Models)
	}
	if body := getModels(t, s, "POST", "/api/models/refresh"); len(body.Models) != 1 || body.Models[0].ID != "claude/sonnet" {
		t.Fatalf("after refresh: %+v", body.Models)
	}
}

func TestSettingsDefaultModel(t *testing.T) {
	claude, openCode := claudeAndOpenRouter()
	s, _ := modelsServer(t, claude, openCode)
	h := s.handler()

	w := doJSON(t, h, "PUT", "/api/assistant/settings", `{"defaultModel":"openrouter/x"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["defaultModel"] != "openrouter/x" {
		t.Fatalf("saved default = %v", got["defaultModel"])
	}
	w = doJSON(t, h, "GET", "/api/assistant/settings", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["defaultModel"] != "openrouter/x" {
		t.Fatalf("read back default = %v", got["defaultModel"])
	}

	if w := doJSON(t, h, "PUT", "/api/assistant/settings", `{"defaultModel":"nope/z"}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "unknown model") {
		t.Fatalf("unknown model: %d %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "PUT", "/api/assistant/settings", `{"defaultModel":""}`); w.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", w.Code, w.Body)
	}
	w = doJSON(t, h, "GET", "/api/assistant/settings", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["defaultModel"] != "" {
		t.Fatalf("default after clearing = %v", got["defaultModel"])
	}

	// With nothing detected, a bare old value still saves, normalized, so
	// settings survive the first seconds before detection finishes.
	empty, _ := modelsServer(t)
	w = doJSON(t, empty.handler(), "PUT", "/api/assistant/settings", `{"jobsModel":"deepseek-v4.1-flash"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("jobs model with an empty catalog: %d %s", w.Code, w.Body)
	}
	var saved map[string]any
	w = doJSON(t, empty.handler(), "GET", "/api/assistant/settings", "")
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved["jobsModel"] != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("saved jobs model = %v", saved["jobsModel"])
	}
	if w := doJSON(t, empty.handler(), "PUT", "/api/assistant/settings", `{"defaultModel":"anything/at/all"}`); w.Code != http.StatusOK {
		t.Fatalf("default model with an empty catalog: %d %s", w.Code, w.Body)
	}
}

func TestCharacterEffectiveModel(t *testing.T) {
	claude, openCode := claudeAndOpenRouter()
	s, _ := modelsServer(t, claude, openCode)
	w := doJSON(t, s.handler(), "GET", "/api/characters", "")
	if w.Code != http.StatusOK {
		t.Fatalf("characters: %d %s", w.Code, w.Body)
	}
	var list []struct {
		ID             string `json:"id"`
		Model          string `json:"model"`
		EffectiveModel string `json:"effectiveModel"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var socrates *struct {
		ID             string `json:"id"`
		Model          string `json:"model"`
		EffectiveModel string `json:"effectiveModel"`
	}
	for i := range list {
		if list[i].ID == "socrates" {
			socrates = &list[i]
		}
	}
	if socrates == nil {
		t.Fatalf("socrates missing from %s", w.Body)
	}
	if socrates.Model != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("model = %q, want the normalized own model", socrates.Model)
	}
	if socrates.EffectiveModel != "claude/opus" {
		t.Fatalf("effectiveModel = %q, want the default model", socrates.EffectiveModel)
	}
}

func TestCreateCharacterModelCheck(t *testing.T) {
	claude, openCode := claudeAndOpenRouter()
	s, _ := modelsServer(t, claude, openCode)
	h := s.handler()

	w := doJSON(t, h, "POST", "/api/characters", `{"name":"Pip","persona":"You are Pip.","model":"openrouter/x"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var made struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil {
		t.Fatal(err)
	}
	if made.Model != "openrouter/x" {
		t.Fatalf("saved model = %q", made.Model)
	}
	if w := doJSON(t, h, "POST", "/api/characters", `{"name":"Pip","persona":"You are Pip.","model":"nope/z"}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "unknown model") {
		t.Fatalf("unknown model: %d %s", w.Code, w.Body)
	}
}

// Turning Claude off saves the list, and the next detection (wired the way
// main.go wires it) drops Claude's models from every picker.
func TestSettingsDisabledAgents(t *testing.T) {
	claude, openCode := claudeAndOpenRouter()
	s, db := modelsServer(t, claude, openCode)
	s.catalog.Off = func(agent string) bool {
		return runner.LoadSettings(context.Background(), db).AgentOff(agent)
	}
	h := s.handler()

	w := doJSON(t, h, "PUT", "/api/assistant/settings", `{"disabledAgents":["claude"]}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"disabledAgents":["claude"]`) {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	body := getModels(t, s, "POST", "/api/models/refresh")
	for _, m := range body.Models {
		if m.Agent == "claude" {
			t.Fatalf("claude model %q still listed", m.ID)
		}
	}
	if body.DefaultModel == "" || strings.HasPrefix(body.DefaultModel, "claude/") {
		t.Fatalf("default = %q, want an opencode model", body.DefaultModel)
	}

	if w := doJSON(t, h, "PUT", "/api/assistant/settings", `{"disabledAgents":["gpt"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown agent: %d %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "PUT", "/api/assistant/settings", `{"disabledAgents":[]}`); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"disabledAgents":[]`) {
		t.Fatalf("clear: %d %s", w.Code, w.Body)
	}
}

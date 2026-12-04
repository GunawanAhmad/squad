package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

func TestJobPresets(t *testing.T) {
	s, _ := characterServer(t)
	w := doJSON(t, s.handler(), "GET", "/api/jobs", "")
	var out []struct {
		ID    string   `json:"id"`
		Title string   `json:"title"`
		Tools []string `json:"tools"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK || len(out) != 2 {
		t.Fatalf("jobs: %d %s", w.Code, w.Body)
	}
	for _, j := range out {
		if j.Title == "" || !slices.Contains(j.Tools, "recall") {
			t.Fatalf("preset %q: %+v", j.ID, j)
		}
	}
	if !slices.Contains(out[1].Tools, "plan_tasks") || !slices.Contains(out[0].Tools, "start_task") {
		t.Fatalf("abilities not expanded: %+v", out)
	}
}

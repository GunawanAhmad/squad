package server

import (
	"context"
	"net/http"
	"time"

	"squad/llm/acp"
	"squad/runner"
)

// handleModels is what the Models screen reads: each agent's status, the
// detected models, the resolved default and jobs choices, and when detection
// last ran. Nothing here starts a session; Refresh does.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.modelsJSON(r.Context()))
}

// handleRefreshModels detects again, then answers with the same shape.
func (s *Server) handleRefreshModels(w http.ResponseWriter, r *http.Request) {
	if s.catalog != nil {
		s.catalog.Refresh(r.Context())
	}
	writeJSON(w, http.StatusOK, s.modelsJSON(r.Context()))
}

func (s *Server) modelsJSON(ctx context.Context) map[string]any {
	snap := acp.Snapshot{}
	if s.catalog != nil {
		snap = s.catalog.Snapshot()
	}
	available := snap.IDs()
	set := s.settings(ctx)
	jobsModel := ""
	if s.runner != nil {
		jobsModel = runner.JobsChoice(available, set)
	}
	detectedAt := ""
	if !snap.DetectedAt.IsZero() {
		detectedAt = snap.DetectedAt.Format(time.RFC3339)
	}
	agents := make([]map[string]any, 0, len(snap.Agents))
	for _, a := range snap.Agents {
		agents = append(agents, map[string]any{
			"name": a.Agent, "status": a.Status, "detail": a.Detail, "signIn": a.SignIn,
		})
	}
	models := make([]map[string]any, 0, len(snap.Models))
	for _, m := range snap.Models {
		models = append(models, map[string]any{"id": m.ID, "name": m.Name, "agent": m.Agent})
	}
	return map[string]any{
		"agents":       agents,
		"models":       models,
		"defaultModel": runner.DefaultModel(available, set.DefaultModel),
		"jobsModel":    jobsModel,
		"detectedAt":   detectedAt,
	}
}

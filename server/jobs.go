package server

import (
	"net/http"

	"squad/agents"
	"squad/character"
)

// handleJobs lists the shipped job presets with their abilities expanded to
// tools, so the form never hard-codes tool names for a preset.
func (s *Server) handleJobs(w http.ResponseWriter, _ *http.Request) {
	presets, err := agents.Jobs[character.JobPreset]()
	if err == nil {
		var jobs []character.JobView
		if jobs, err = character.ExpandJobs(presets); err == nil {
			writeJSON(w, http.StatusOK, jobs)
			return
		}
	}
	serverError(w, "job presets", err)
}

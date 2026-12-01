package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"squad/llm"
	"squad/runner"
)

// App-wide settings: time zone, day boundary and jobs model are everyone's;
// the check-in times are the daily agent's. The path stays /api/assistant/
// settings because the daily agent's profile sheet is where they are edited.

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, settingsJSON(s.settings(r.Context())))
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TZ           *string `json:"tz,omitempty"`
		DayStartsAt  *string `json:"dayStartsAt,omitempty"`
		MorningAt    *string `json:"morningAt,omitempty"`
		EveningAt    *string `json:"eveningAt,omitempty"`
		JobsModel    *string `json:"jobsModel,omitempty"`
		DefaultModel *string `json:"defaultModel,omitempty"`
		// DisabledAgents replaces the whole list; the Models screen refreshes
		// detection after saving it.
		DisabledAgents *[]string `json:"disabledAgents,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	vals := map[string]string{}
	if req.TZ != nil {
		if _, err := time.LoadLocation(strings.TrimSpace(*req.TZ)); err != nil {
			http.Error(w, "unknown time zone", http.StatusBadRequest)
			return
		}
		vals[runner.SettingTZ] = strings.TrimSpace(*req.TZ)
	}
	for name, pair := range map[string]struct {
		key string
		val *string
	}{
		"dayStartsAt": {runner.SettingDayStartsAt, req.DayStartsAt},
		"morningAt":   {runner.SettingMorningAt, req.MorningAt},
		"eveningAt":   {runner.SettingEveningAt, req.EveningAt},
	} {
		if pair.val == nil {
			continue
		}
		d, err := runner.ParseClock(*pair.val)
		if err != nil {
			http.Error(w, name+": "+err.Error(), http.StatusBadRequest)
			return
		}
		vals[pair.key] = runner.ClockString(d)
	}
	available := s.available()
	if req.JobsModel != nil {
		v := llm.NormalizeChoice(strings.TrimSpace(*req.JobsModel))
		if v != "" && len(available) > 0 && !slices.Contains(available, v) {
			http.Error(w, "unknown model", http.StatusBadRequest)
			return
		}
		vals[runner.SettingJobsModel] = v
	}
	if req.DefaultModel != nil {
		v := llm.NormalizeChoice(strings.TrimSpace(*req.DefaultModel))
		if v != "" && len(available) > 0 && !slices.Contains(available, v) {
			http.Error(w, "unknown model", http.StatusBadRequest)
			return
		}
		vals[runner.SettingDefaultModel] = v
	}
	if req.DisabledAgents != nil {
		for _, a := range *req.DisabledAgents {
			if a != string(llm.ClaudeProvider) && a != string(llm.OpenCodeProvider) {
				http.Error(w, "unknown agent", http.StatusBadRequest)
				return
			}
		}
		vals[runner.SettingDisabledAgents] = strings.Join(*req.DisabledAgents, ",")
	}
	if err := s.records.SetSettings(r.Context(), vals); err != nil {
		serverError(w, "save settings", err)
		return
	}
	writeJSON(w, http.StatusOK, settingsJSON(s.settings(r.Context())))
}

func settingsJSON(set runner.Settings) map[string]any {
	return map[string]any{
		"tz":           set.TZ,
		"dayStartsAt":  runner.ClockString(set.DayStartsAt),
		"morningAt":    runner.ClockString(set.MorningAt),
		"eveningAt":    runner.ClockString(set.EveningAt),
		"jobsModel":    set.JobsModel,
		"defaultModel": set.DefaultModel,
		// Never null, so the browser can always .includes() it.
		"disabledAgents": append([]string{}, set.DisabledAgents...),
	}
}

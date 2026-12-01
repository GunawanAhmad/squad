package runner

import (
	"errors"
	"slices"

	"squad/llm"
)

// ErrNoModel is what background work fails with when nothing is detected and
// no jobs_model setting rescues it.
var ErrNoModel = errors.New("no model available: sign in an agent on the Models screen")

// JobsChoice is the picker id the jobs run on: the jobs_model setting when it
// is set and available, else the default model. Empty means nothing is
// detected and nothing is set.
func JobsChoice(available []string, set Settings) string {
	choice := llm.NormalizeChoice(set.JobsModel)
	if choice != "" && (len(available) == 0 || slices.Contains(available, choice)) {
		return choice
	}
	return DefaultModel(available, set.DefaultModel)
}

// DefaultModel is the model every character falls back to: the default_model
// setting when it is set and still available, else the first detected model.
// An empty catalog still honours the setting, so settings survive the first
// seconds before detection finishes.
func DefaultModel(available []string, setting string) string {
	if choice := llm.NormalizeChoice(setting); choice != "" && (len(available) == 0 || slices.Contains(available, choice)) {
		return choice
	}
	if len(available) > 0 {
		return available[0]
	}
	return ""
}

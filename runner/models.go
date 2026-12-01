package runner

import (
	"slices"

	"squad/llm"
)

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

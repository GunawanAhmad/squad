// Package agents holds the shipped agent definitions, one JSON file each,
// embedded into the binary. builtin/ agents are on from the first run;
// marketplace/ agents are listed in the app and join the roster only when
// installed. To ship a new agent, drop a file into one of the two folders.
package agents

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
)

//go:embed builtin marketplace jobs
var files embed.FS

// Builtin returns the agents that are always in the roster, in file-name order.
func Builtin[T any]() ([]T, error) { return read[T]("builtin") }

// Marketplace returns the agents that can be installed, in file-name order.
func Marketplace[T any]() ([]T, error) { return read[T]("marketplace") }

// Jobs returns the job presets the character form offers, in file-name order.
func Jobs[T any]() ([]T, error) { return read[T]("jobs") }

// read is generic so this package stays free of the character package, which
// owns the Character type and its validation.
func read[T any](dir string) ([]T, error) {
	names, err := fs.Glob(files, dir+"/*.json")
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(names))
	for _, name := range names {
		raw, err := files.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var a T
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("agents/%s: %w", name, err)
		}
		out = append(out, a)
	}
	return out, nil
}

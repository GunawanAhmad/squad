package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// maxFileRead is what a reviewer can pull from one file.
const maxFileRead = 200 * 1024

// listFilesTool lists one level of the project folder. A project turn gets it
// only when the project has a folder; it never leaves that folder.
func listFilesTool() *Tool {
	return &Tool{
		Name:        "list_files",
		Description: "List one folder inside the project. path is relative to the project folder; directories end with /. Read-only.",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"path": map[string]any{"type": "string", "description": "a folder inside the project; optional"}},
		},
		Run: func(_ context.Context, env Env, raw string) (Result, error) {
			var args struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				return Result{}, fmt.Errorf("bad arguments: %w", err)
			}
			dir, err := insideFolder(env.Folder, args.Path)
			if err != nil {
				return Result{}, err
			}
			info, err := os.Stat(dir)
			if err != nil {
				return Result{}, fmt.Errorf("no such folder")
			}
			if !info.IsDir() {
				return Result{}, fmt.Errorf("%s is a file, not a folder", args.Path)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				return Result{}, err
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			var lines []string
			for _, e := range entries {
				if len(lines) == 500 {
					lines = append(lines, "… (more entries not shown)")
					break
				}
				if e.IsDir() {
					lines = append(lines, e.Name()+"/")
				} else {
					lines = append(lines, e.Name())
				}
			}
			if len(lines) == 0 {
				return text("The folder is empty."), nil
			}
			return text(strings.Join(lines, "\n")), nil
		},
	}
}

// readFileTool reads one text file inside the project folder, capped.
func readFileTool() *Tool {
	return &Tool{
		Name:        "read_file",
		Description: "Read a text file inside the project. path is relative to the project folder. Read-only, up to 200 KB.",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}},
		Run: func(_ context.Context, env Env, raw string) (Result, error) {
			var args struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				return Result{}, fmt.Errorf("bad arguments: %w", err)
			}
			if strings.TrimSpace(args.Path) == "" {
				return Result{}, fmt.Errorf("%w: path is required", ErrInvalid)
			}
			path, err := insideFolder(env.Folder, args.Path)
			if err != nil {
				return Result{}, err
			}
			info, err := os.Stat(path)
			if err != nil {
				return Result{}, fmt.Errorf("no such file")
			}
			if info.IsDir() {
				return Result{}, fmt.Errorf("%s is a folder, not a file", args.Path)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return Result{}, err
			}
			cut := false
			if len(data) > maxFileRead {
				data, cut = data[:maxFileRead], true
			}
			out := strings.ToValidUTF8(string(data), "")
			if cut {
				out += "\n\n(truncated at 200 KB)"
			}
			return text(out), nil
		},
	}
}

// insideFolder resolves a project-relative path and refuses anything that is
// not the project folder or under it, including through a symlink.
func insideFolder(folder, raw string) (string, error) {
	if strings.TrimSpace(folder) == "" {
		return "", errors.New("this run has no project folder")
	}
	root, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return "", errors.New("the project folder is not available")
	}
	p := strings.TrimSpace(raw)
	if p == "" {
		return root, nil
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("%s is not there", raw)
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the project folder", raw)
	}
	return real, nil
}

package coding

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DefaultIgnores keep build output and dependencies out of the snapshots, on
// top of the folder's own .gitignore files.
var DefaultIgnores = []string{"node_modules/", ".venv/", "target/", "dist/", ".git/"}

// The size guard: a folder that would snapshot more than this doesn't start a
// task. Variables so tests can lower them.
var (
	MaxSnapshotFiles       = 20000
	MaxSnapshotBytes int64 = 200 << 20
)

// Shadow is a hidden git repo the app keeps outside a Direct-mode folder: a
// snapshot before and after every turn gives the turn's diff and its undo,
// whether or not the folder is a git repo itself. The folder's own .git is
// never touched.
type Shadow struct {
	GitDir, WorkTree string
}

// OpenShadow opens the shadow repo, creating it on first use.
func OpenShadow(ctx context.Context, gitDir, workTree string) (*Shadow, error) {
	s := &Shadow{GitDir: gitDir, WorkTree: workTree}
	if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(gitDir), 0o755); err != nil {
			return nil, err
		}
		if _, err := s.run(ctx, "init", "-q", "--bare", gitDir); err != nil {
			return nil, err
		}
		if _, err := s.git(ctx, "config", "core.bare", "false"); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	exclude := strings.Join(DefaultIgnores, "\n") + "\n"
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(gitDir, "info", "exclude"), []byte(exclude), 0o644); err != nil {
		return nil, err
	}
	return s, nil
}

// git runs one command on the shadow repo. Neither the user's git config nor
// the system's is read, so no hook, filter or fsmonitor of theirs (or one the
// agent wrote) runs here.
func (s *Shadow) git(ctx context.Context, args ...string) (string, error) {
	return s.run(ctx, append([]string{"--git-dir=" + s.GitDir, "--work-tree=" + s.WorkTree}, args...)...)
}

func (s *Shadow) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = s.WorkTree
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=squad", "GIT_AUTHOR_EMAIL=squad@squad.local",
		"GIT_COMMITTER_NAME=squad", "GIT_COMMITTER_EMAIL=squad@squad.local",
	)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("shadow git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// Measure is how many files and bytes the next snapshot would hold.
func (s *Shadow) Measure(ctx context.Context) (files int, size int64, err error) {
	out, err := s.git(ctx, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return 0, 0, err
	}
	for _, name := range strings.Split(out, "\x00") {
		if name == "" {
			continue
		}
		info, err := os.Lstat(filepath.Join(s.WorkTree, name))
		if err != nil || info.IsDir() {
			continue // gone since the listing, or a nested repo
		}
		files++
		size += info.Size()
	}
	return files, size, nil
}

// Snapshot commits the folder as it is now and returns the commit id.
func (s *Shadow) Snapshot(ctx context.Context, msg string) (string, error) {
	if _, err := s.git(ctx, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := s.git(ctx, "commit", "-q", "--allow-empty", "--no-verify", "-m", msg); err != nil {
		return "", err
	}
	id, err := s.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(id), err
}

// Diff is the unified diff between two snapshots.
func (s *Shadow) Diff(ctx context.Context, from, to string) (string, error) {
	return s.git(ctx, "diff", "--no-color", "--no-ext-diff", from, to)
}

// Changed lists the paths that differ between two snapshots.
func (s *Shadow) Changed(ctx context.Context, from, to string) ([]string, error) {
	out, err := s.git(ctx, "diff", "--name-only", "--no-renames", "-z", from, to)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// UndoResult says which files an undo put back and which it left alone.
type UndoResult struct {
	Restored []string `json:"restored"`
	Skipped  []string `json:"skipped"`
}

// blob is the object id of path in a snapshot, or "" when it has none.
func (s *Shadow) blob(ctx context.Context, commit, path string) string {
	id, err := s.git(ctx, "rev-parse", "-q", "--verify", commit+":"+path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(id)
}

// onDisk is the object id the file on disk would have, or "" when it is gone.
func (s *Shadow) onDisk(ctx context.Context, path string) (string, error) {
	if _, err := os.Lstat(filepath.Join(s.WorkTree, path)); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	id, err := s.git(ctx, "hash-object", "--", path)
	return strings.TrimSpace(id), err
}

// insideTree reports whether path's parent folder, with every link resolved,
// is still inside the folder: the agent may have swapped a folder for a link
// pointing elsewhere, and undo runs outside the sandbox.
func (s *Shadow) insideTree(path string) bool {
	root, err := filepath.EvalSymlinks(s.WorkTree)
	if err != nil {
		return false
	}
	dir := filepath.Dir(filepath.Join(s.WorkTree, path))
	for {
		if _, err := os.Lstat(dir); err == nil {
			break
		}
		if dir == s.WorkTree || dir == filepath.Dir(dir) {
			return false
		}
		dir = filepath.Dir(dir) // a folder undo will create: check its nearest existing parent
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	return real == root || strings.HasPrefix(real, root+string(filepath.Separator))
}

// Undo puts the listed paths back as they were in before. A file is restored
// only while it still matches after: a file the user changed since is
// skipped, never overwritten.
func (s *Shadow) Undo(ctx context.Context, before, after string, paths []string) (UndoResult, error) {
	var res UndoResult
	for _, p := range paths {
		if !filepath.IsLocal(p) || !s.insideTree(p) {
			return res, fmt.Errorf("undo: path %q is outside the folder", p)
		}
		now, err := s.onDisk(ctx, p)
		if err != nil {
			return res, err
		}
		if now != s.blob(ctx, after, p) {
			res.Skipped = append(res.Skipped, p)
			continue
		}
		full := filepath.Join(s.WorkTree, p)
		old := s.blob(ctx, before, p)
		if old == "" {
			if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return res, err
			}
			res.Restored = append(res.Restored, p)
			continue
		}
		content, err := s.git(ctx, "cat-file", "blob", old)
		if err != nil {
			return res, err
		}
		mode := os.FileMode(0o644)
		if entry, err := s.git(ctx, "ls-tree", before, "--", p); err == nil && strings.HasPrefix(entry, "100755") {
			mode = 0o755
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return res, err
		}
		// A link in the file's place is replaced, never written through.
		if info, err := os.Lstat(full); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(full); err != nil {
				return res, err
			}
		}
		if err := os.WriteFile(full, []byte(content), mode); err != nil {
			return res, err
		}
		res.Restored = append(res.Restored, p)
	}
	return res, nil
}

package coding

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func shadow(t *testing.T) (*Shadow, string) {
	t.Helper()
	folder := t.TempDir()
	s, err := OpenShadow(context.Background(), filepath.Join(t.TempDir(), "1.git"), folder)
	if err != nil {
		t.Fatal(err)
	}
	return s, folder
}

func snap(t *testing.T, s *Shadow) string {
	t.Helper()
	id, err := s.Snapshot(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestSnapshotIgnoresDefaults(t *testing.T) {
	s, folder := shadow(t)
	before := snap(t, s)
	write(t, folder, "node_modules/x.js", "x")
	write(t, folder, "a.go", "package a")
	after := snap(t, s)
	got, err := s.Changed(context.Background(), before, after)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"a.go"}) {
		t.Fatalf("changed = %v, want [a.go]", got)
	}
}

func TestSnapshotLeavesUserRepoAlone(t *testing.T) {
	s, folder := shadow(t)
	gitOut(t, folder, "init", "-q")
	write(t, folder, "a.go", "package a")
	statusBefore := gitOut(t, folder, "status", "--porcelain")
	snap(t, s)
	write(t, folder, "a.go", "package b")
	snap(t, s)
	write(t, folder, "a.go", "package a")
	if got := gitOut(t, folder, "status", "--porcelain"); got != statusBefore {
		t.Fatalf("user repo status changed:\n%s\nwant:\n%s", got, statusBefore)
	}
	if out, err := exec.Command("git", "-C", folder, "rev-parse", "HEAD").CombinedOutput(); err == nil {
		t.Fatalf("user repo got a commit: %s", out)
	}
}

func TestMeasureCountsWhatSnapshotAdds(t *testing.T) {
	s, folder := shadow(t)
	for _, n := range []string{"a", "b", "c"} {
		write(t, folder, n, "0123456789")
	}
	write(t, folder, "node_modules/big", strings.Repeat("x", 1000))
	files, bytes, err := s.Measure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if files != 3 || bytes != 30 {
		t.Fatalf("measure = %d files %d bytes, want 3 / 30", files, bytes)
	}
}

func TestDiffShowsTurn(t *testing.T) {
	s, folder := shadow(t)
	write(t, folder, "f.txt", "a\n")
	before := snap(t, s)
	write(t, folder, "f.txt", "b\n")
	after := snap(t, s)
	diff, err := s.Diff(context.Background(), before, after)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "-a") || !strings.Contains(diff, "+b") {
		t.Fatalf("diff:\n%s", diff)
	}
}

func TestUndoRestoresUntouched(t *testing.T) {
	s, folder := shadow(t)
	write(t, folder, "a.go", "old")
	before := snap(t, s)
	write(t, folder, "a.go", "new")
	write(t, folder, "new.go", "brand new")
	after := snap(t, s)
	res, err := s.Undo(context.Background(), before, after, []string{"a.go", "new.go"})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, folder, "a.go"); got != "old" {
		t.Fatalf("a.go = %q, want old", got)
	}
	if _, err := os.Stat(filepath.Join(folder, "new.go")); !os.IsNotExist(err) {
		t.Fatalf("new.go still there: %v", err)
	}
	if len(res.Restored) != 2 || len(res.Skipped) != 0 {
		t.Fatalf("result: %+v", res)
	}
}

func TestUndoSkipsUserEdit(t *testing.T) {
	s, folder := shadow(t)
	write(t, folder, "a.go", "old")
	before := snap(t, s)
	write(t, folder, "a.go", "agent")
	after := snap(t, s)
	write(t, folder, "a.go", "mine")
	res, err := s.Undo(context.Background(), before, after, []string{"a.go"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Skipped, []string{"a.go"}) || len(res.Restored) != 0 {
		t.Fatalf("result: %+v", res)
	}
	if got := read(t, folder, "a.go"); got != "mine" {
		t.Fatalf("a.go = %q, want mine", got)
	}
}

func TestUndoOnlyListedPaths(t *testing.T) {
	s, folder := shadow(t)
	write(t, folder, "a.go", "a0")
	write(t, folder, "b.go", "b0")
	before := snap(t, s)
	write(t, folder, "a.go", "a1")
	write(t, folder, "b.go", "b1")
	after := snap(t, s)
	if _, err := s.Undo(context.Background(), before, after, []string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	if read(t, folder, "a.go") != "a0" || read(t, folder, "b.go") != "b1" {
		t.Fatalf("a.go %q b.go %q", read(t, folder, "a.go"), read(t, folder, "b.go"))
	}
}

func TestUndoRefusesPathsOutsideFolder(t *testing.T) {
	s, folder := shadow(t)
	write(t, folder, "a.go", "a")
	before := snap(t, s)
	after := snap(t, s)
	for _, p := range []string{"../x", "/etc/passwd"} {
		if _, err := s.Undo(context.Background(), before, after, []string{p}); err == nil {
			t.Fatalf("undo %q: no error", p)
		}
	}
}

func TestUndoRefusesSymlinkedParent(t *testing.T) {
	s, folder := shadow(t)
	outside := t.TempDir()
	write(t, folder, "d/x", "old")
	before := snap(t, s)
	// The agent swaps d/ for a link to somewhere outside the folder.
	if err := os.RemoveAll(filepath.Join(folder, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "d")); err != nil {
		t.Fatal(err)
	}
	after := snap(t, s)
	if _, err := s.Undo(context.Background(), before, after, []string{"d/x"}); err == nil {
		t.Fatal("undo wrote through a link out of the folder")
	}
	if _, err := os.Stat(filepath.Join(outside, "x")); !os.IsNotExist(err) {
		t.Fatalf("file written outside the folder: %v", err)
	}
}

package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"squad/tools"
)

func folderEnv(folder string, allowed ...string) tools.Env {
	return tools.Env{Folder: folder, Allowed: allowed}
}

func tryTool(t *testing.T, env tools.Env, name, args string) (tools.Result, error) {
	t.Helper()
	return tools.New().Run(context.Background(), env, name, args)
}

func testFolder(t *testing.T) (folder, secret string) {
	t.Helper()
	parent := t.TempDir()
	folder = filepath.Join(parent, "project")
	if err := os.MkdirAll(filepath.Join(folder, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "README.md"), []byte("# Shop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	secret = filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(secret, []byte("do not read"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../secret.txt", filepath.Join(folder, "link.txt")); err != nil {
		t.Fatal(err)
	}
	return folder, secret
}

func TestListFilesReadsOneLevel(t *testing.T) {
	folder, _ := testFolder(t)
	env := folderEnv(folder, "list_files")
	res, err := tryTool(t, env, "list_files", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "README.md") || !strings.Contains(res.Text, "src/") {
		t.Fatalf("root listing: %q", res.Text)
	}
	res, err = tryTool(t, env, "list_files", `{"path":"src"}`)
	if err != nil || !strings.Contains(res.Text, "main.go") {
		t.Fatalf("src listing: %q, %v", res.Text, err)
	}
	if _, err := tryTool(t, env, "list_files", `{"path":"README.md"}`); err == nil {
		t.Fatal("a file path was listed")
	}
}

func TestReadFileInsideProject(t *testing.T) {
	folder, _ := testFolder(t)
	env := folderEnv(folder, "read_file")
	res, err := tryTool(t, env, "read_file", `{"path":"src/main.go"}`)
	if err != nil || !strings.Contains(res.Text, "package main") {
		t.Fatalf("read: %q, %v", res.Text, err)
	}
	if _, err := tryTool(t, env, "read_file", `{"path":"src"}`); err == nil {
		t.Fatal("a directory was read")
	}
}

func TestFolderToolsRefuseOutside(t *testing.T) {
	folder, secret := testFolder(t)
	env := folderEnv(folder, "read_file", "list_files")
	for _, path := range []string{"../secret.txt", secret, "/etc/passwd", "link.txt"} {
		args := `{"path":"` + path + `"}`
		if _, err := tryTool(t, env, "read_file", args); err == nil {
			t.Fatalf("read_file accepted %q", path)
		}
	}
	if _, err := tryTool(t, folderEnv("", "read_file", "list_files"), "read_file", `{"path":"README.md"}`); err == nil {
		t.Fatal("a card run without a folder used the tools")
	}
	if _, err := tryTool(t, folderEnv("", "read_file", "list_files"), "list_files", `{}`); err == nil {
		t.Fatal("a card run without a folder listed files")
	}
}

func TestReadFileTruncates(t *testing.T) {
	folder := t.TempDir()
	big := strings.Repeat("x", 210*1024)
	if err := os.WriteFile(filepath.Join(folder, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := tryTool(t, folderEnv(folder, "read_file"), "read_file", `{"path":"big.txt"}`)
	if err != nil || !strings.Contains(res.Text, "truncated") {
		t.Fatalf("truncate: %d chars, %v", len(res.Text), err)
	}
}

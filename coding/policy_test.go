package coding

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func policyInput(t *testing.T) (PolicyInput, string) {
	t.Helper()
	home := t.TempDir()
	folder := filepath.Join(home, "code", "p")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	return PolicyInput{
		Home: home, Folder: folder,
		CodeHome: filepath.Join(home, "squad", "agent-home", "opencode-code"),
		AgentNPM: filepath.Join(home, "squad", "agent-home", "npm"),
		PathEnv:  "/usr/bin",
		LLMHosts: []string{"opencode.ai"},
	}, home
}

func TestPolicyDirect(t *testing.T) {
	in, home := policyInput(t)
	s := Policy(in)
	if want := []string{in.Folder, in.CodeHome, "/tmp"}; !slices.Equal(s.Filesystem.AllowWrite, want) {
		t.Fatalf("allowWrite = %v, want %v", s.Filesystem.AllowWrite, want)
	}
	if !slices.Contains(s.Filesystem.DenyRead, home) {
		t.Fatalf("denyRead %v lacks home", s.Filesystem.DenyRead)
	}
	for _, p := range []string{in.Folder, in.CodeHome, in.AgentNPM} {
		if !slices.Contains(s.Filesystem.AllowRead, p) {
			t.Fatalf("allowRead %v lacks %s", s.Filesystem.AllowRead, p)
		}
	}
}

func TestPolicyGitFolderDeniesDotGit(t *testing.T) {
	in, _ := policyInput(t)
	if s := Policy(in); len(s.Filesystem.DenyWrite) != 0 {
		t.Fatalf("not a repo: denyWrite = %v", s.Filesystem.DenyWrite)
	}
	in.FolderIsGit = true
	if s := Policy(in); !slices.Equal(s.Filesystem.DenyWrite, []string{filepath.Join(in.Folder, ".git")}) {
		t.Fatalf("repo: denyWrite = %v", s.Filesystem.DenyWrite)
	}
}

func TestPolicyPathDirsUnderHomeOnly(t *testing.T) {
	in, home := policyInput(t)
	cargo, gobin := filepath.Join(home, ".cargo", "bin"), filepath.Join(home, "go", "bin")
	in.PathEnv = "/usr/bin:" + cargo + ":" + gobin
	s := Policy(in)
	if !slices.Contains(s.Filesystem.AllowRead, cargo) || !slices.Contains(s.Filesystem.AllowRead, gobin) {
		t.Fatalf("allowRead %v lacks PATH dirs under home", s.Filesystem.AllowRead)
	}
	if slices.Contains(s.Filesystem.AllowRead, "/usr/bin") {
		t.Fatalf("allowRead has /usr/bin, which is readable anyway: %v", s.Filesystem.AllowRead)
	}
}

func TestPolicyInstallRoot(t *testing.T) {
	in, home := policyInput(t)
	root := filepath.Join(home, ".local", "share", "fnm", "v22", "installation")
	in.Binaries = []string{filepath.Join(root, "bin", "node"), filepath.Join(home, ".opencode", "opencode")}
	s := Policy(in)
	if !slices.Contains(s.Filesystem.AllowRead, root) {
		t.Fatalf("allowRead %v lacks install root %s", s.Filesystem.AllowRead, root)
	}
	if !slices.Contains(s.Filesystem.AllowRead, filepath.Join(home, ".opencode")) {
		t.Fatalf("allowRead %v lacks the folder of a binary outside bin/", s.Filesystem.AllowRead)
	}
}

func TestPolicySecretsAlwaysDenied(t *testing.T) {
	in, home := policyInput(t)
	in.PathEnv = filepath.Join(home, ".config", "emacs", "bin")
	s := Policy(in)
	cfg := filepath.Join(home, ".config")
	if !slices.Contains(s.Filesystem.DenyRead, cfg) {
		t.Fatalf("denyRead %v lacks %s", s.Filesystem.DenyRead, cfg)
	}
	if slices.Contains(s.Filesystem.AllowRead, filepath.Join(cfg, "emacs", "bin")) {
		t.Fatalf("allowRead re-opens a folder inside %s: %v", cfg, s.Filesystem.AllowRead)
	}
	for _, name := range SecretPaths {
		if !slices.Contains(s.Filesystem.DenyRead, filepath.Join(home, name)) {
			t.Fatalf("denyRead lacks %s", name)
		}
	}
}

func TestPolicyCredentialsFiles(t *testing.T) {
	in, home := policyInput(t)
	cargo := filepath.Join(home, ".cargo")
	write(t, cargo, "bin/cargo", "x")
	write(t, cargo, "credentials.toml", "secret")
	in.Binaries = []string{filepath.Join(cargo, "bin", "cargo")}
	s := Policy(in)
	if !slices.Contains(s.Filesystem.DenyRead, filepath.Join(cargo, "credentials.toml")) {
		t.Fatalf("denyRead %v lacks the credentials file", s.Filesystem.DenyRead)
	}
	// srt lets allowRead win over denyRead, so a root holding credentials is
	// never opened whole: only the binary's own folder is.
	if slices.Contains(s.Filesystem.AllowRead, cargo) || !slices.Contains(s.Filesystem.AllowRead, filepath.Join(cargo, "bin")) {
		t.Fatalf("allowRead %v: want %s/bin, not %s", s.Filesystem.AllowRead, cargo, cargo)
	}
}

func TestPolicyNetwork(t *testing.T) {
	in, _ := policyInput(t)
	in.ToolServer = "localhost:4123"
	s := Policy(in)
	want := append(append([]string{"opencode.ai"}, Registries...), "localhost:4123")
	if !slices.Equal(s.Network.AllowedDomains, want) {
		t.Fatalf("allowedDomains = %v, want %v", s.Network.AllowedDomains, want)
	}
	if slices.Contains(s.Network.AllowedDomains, "github.com") {
		t.Fatal("git host allowed")
	}
}

func TestReadListIsAllowRead(t *testing.T) {
	in, _ := policyInput(t)
	s := Policy(in)
	if !slices.Equal(ReadList(s), s.Filesystem.AllowRead) {
		t.Fatal("ReadList differs from allowRead")
	}
}

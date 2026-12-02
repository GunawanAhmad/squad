package coding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SrtSettings is the settings file srt (sandbox-runtime) reads for one task's
// agent process. The keys are the ones the spike confirmed on 0.0.83.
type SrtSettings struct {
	Filesystem SrtFilesystem `json:"filesystem"`
	Network    SrtNetwork    `json:"network"`
}

type SrtFilesystem struct {
	DenyRead   []string `json:"denyRead"`
	AllowRead  []string `json:"allowRead"`
	AllowWrite []string `json:"allowWrite"`
	DenyWrite  []string `json:"denyWrite"`
}

type SrtNetwork struct {
	AllowedDomains []string `json:"allowedDomains"`
	DeniedDomains  []string `json:"deniedDomains"`
}

// PolicyInput is what one task's policy is built from.
type PolicyInput struct {
	Home        string   // the user's home folder
	Folder      string   // the project folder, resolved
	FolderIsGit bool     // Direct mode then denies writes to its .git
	CodeHome    string   // agent-home/opencode-code
	AgentNPM    string   // agent-home/npm (srt and its helpers)
	PathEnv     string   // the user's $PATH
	Binaries    []string // absolute, symlink-resolved programs the box starts: the agent, node
	LLMHosts    []string // the agent's model API hosts
	LockFiles   []string // files the agent reads but must never change (its settings)
	ToolServer  string   // "localhost:<port>": the app's MCP tool server
}

// Registries are the package registries a task may download from.
var Registries = []string{"proxy.golang.org", "sum.golang.org", "registry.npmjs.org", "pypi.org", "files.pythonhosted.org"}

// SecretPaths, under the home folder, are never readable in the box, even when
// a toolchain folder inside one is on PATH.
var SecretPaths = []string{".ssh", ".gnupg", ".config", ".aws", ".docker", ".kube", ".netrc", ".git-credentials"}

// Policy builds the srt settings for a Direct-mode task: write only the
// folder, the coding home and /tmp; read nothing of the home folder except the
// folder, the coding home and the toolchains; reach only the model API, the
// package registries and the app's tool server.
func Policy(in PolicyInput) SrtSettings {
	home := filepath.Clean(in.Home)
	under := func(p, dir string) bool {
		return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
	}
	secret := func(p string) bool {
		for _, name := range SecretPaths {
			if under(p, filepath.Join(home, name)) {
				return true
			}
		}
		return false
	}

	var deny []string
	read := []string{filepath.Clean(in.Folder), filepath.Clean(in.CodeHome), filepath.Clean(in.AgentNPM)}
	add := func(p string) {
		p = filepath.Clean(p)
		if !under(p, home) || secret(p) || slices.Contains(read, p) {
			return
		}
		read = append(read, p)
	}
	for _, dir := range filepath.SplitList(in.PathEnv) {
		if dir != "" {
			add(dir)
		}
	}
	for _, bin := range in.Binaries {
		dir := filepath.Dir(bin)
		root := dir
		if filepath.Base(dir) == "bin" {
			root = filepath.Dir(dir)
		}
		// srt lets allowRead win over denyRead: a root that holds credentials
		// is never opened whole, only the binary's own folder.
		if creds := credentialFiles(root); len(creds) > 0 {
			deny = append(deny, creds...)
			root = dir
		}
		add(root)
	}

	denyRead := []string{home}
	for _, name := range SecretPaths {
		denyRead = append(denyRead, filepath.Join(home, name))
	}
	denyRead = append(denyRead, deny...)

	var denyWrite []string
	if in.FolderIsGit {
		denyWrite = append(denyWrite, filepath.Join(in.Folder, ".git"))
	}
	denyWrite = append(denyWrite, in.LockFiles...)

	domains := append(append([]string{}, in.LLMHosts...), Registries...)
	if in.ToolServer != "" {
		domains = append(domains, in.ToolServer)
	}
	return SrtSettings{
		Filesystem: SrtFilesystem{
			DenyRead:   denyRead,
			AllowRead:  read,
			AllowWrite: []string{filepath.Clean(in.Folder), filepath.Clean(in.CodeHome), "/tmp"},
			DenyWrite:  denyWrite,
		},
		Network: SrtNetwork{AllowedDomains: domains, DeniedDomains: []string{}},
	}
}

// credentialFiles finds credentials* files in root and one level below.
func credentialFiles(root string) []string {
	var out []string
	for _, pattern := range []string{"credentials*", "*/credentials*"} {
		matches, _ := filepath.Glob(filepath.Join(root, pattern))
		out = append(out, matches...)
	}
	return out
}

// ReadList is what the box may read, for the Projects screen.
func ReadList(s SrtSettings) []string { return s.Filesystem.AllowRead }

// WritePolicy writes the settings file srt is started with.
func WritePolicy(path string, s SrtSettings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

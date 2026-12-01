package main

import (
	"bufio"
	"context"
	"embed"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"squad/daily"
	"strings"
	"syscall"
	"time"

	"squad/agents"
	"squad/backup"
	"squad/character"
	"squad/llm"
	"squad/llm/acp"
	"squad/runner"
	"squad/server"
	"squad/store"
	"squad/tools"
)

//go:embed web
var webFS embed.FS

// Stateless: the tools themselves keep no state (store-backed tools arrive in L-2).
// toolRegistry is the shared tools plus each capability's own.
var toolRegistry = func() *tools.Registry {
	r := tools.New()
	daily.Register(r)
	return r
}()

// jobsModel runs the background work (room share gate, day close, summary,
// character drafts) on OpenCode, whichever agents are installed.
// settings.jobs_model overrides it.
const jobsModel = "claude-haiku-5-5"

func main() {
	loadDotEnv(".env")
	if os.Getenv("OPENCODE_API_KEY") == "" {
		log.Fatal("OPENCODE_API_KEY is not set (see .env.example)")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is not set (see .env.example)")
	}

	builtin, err := agents.Builtin[character.Character]()
	if err != nil {
		log.Fatal(err)
	}
	market, err := agents.Marketplace[character.Character]()
	if err != nil {
		log.Fatal(err)
	}
	// Every shipped agent installed at once must still be a valid roster.
	if err := character.Validate(append(slices.Clone(builtin), market...), toolRegistry); err != nil {
		log.Fatal(err)
	}

	db, err := store.Open(context.Background(), dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	chars, err := character.Load(context.Background(), builtin, market, toolRegistry, db)
	if err != nil {
		log.Fatal(err)
	}

	// Semantic search (M-10): opt-in until the keyword-vs-hybrid comparison
	// is recorded. With EMBEDDINGS_URL unset, search is keyword-only and no
	// worker runs. If Ollama is down, embeddings wait and search still works.
	var embedder llm.Embedder
	if url := os.Getenv("EMBEDDINGS_URL"); url != "" {
		embedder = llm.NewOpenAIEmbeddings(url, "ollama", envOr("EMBEDDINGS_MODEL", "bge-m3"), 1024)
		go (&runner.EmbedWorker{Store: db, Embedder: embedder}).Run(context.Background())
	}

	// Chat turns run through real agents over ACP, one process per kind and
	// one session per turn. Each writes its own home on every start; the
	// agents get no app environment, only PATH, HOME and their own key.
	home, err := filepath.Abs("agent-home")
	if err != nil {
		log.Fatal(err)
	}
	agentTools, err := acp.NewToolServer()
	if err != nil {
		log.Fatal(err)
	}
	claudeAgent, err := acp.NewClaude(acp.Config{Home: filepath.Join(home, "claude"), Tools: agentTools},
		filepath.Join(home, "npm", "node_modules", ".bin", "claude-agent-acp"))
	if err != nil {
		log.Fatal(err)
	}
	openCodeAgent, err := acp.NewOpenCode(acp.Config{Home: filepath.Join(home, "opencode"), Tools: agentTools},
		"opencode", os.Getenv("OPENCODE_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	// The agents are children of this process, each in its own process group,
	// so `dev` and Ctrl+C do not reach them: stop them here.
	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stopping
		_ = claudeAgent.Close()
		_ = openCodeAgent.Close()
		_ = agentTools.Close()
		os.Exit(0)
	}()

	backup := backup.New(backup.Dir)
	turns := runner.New(runner.Config{
		Store: db,
		Tools: toolRegistry,
		Models: map[string]llm.Model{
			string(llm.OpenCodeProvider): openCodeAgent,
			string(llm.ClaudeProvider):   claudeAgent,
		},
		// The background work stays on the OpenCode API: one structured call
		// is cheaper than an agent session, and it has no tools to run.
		Jobs:       openCodeModel(),
		DB:         db,
		Embedder:   embedder,
		Memory:     character.Memory(chars, db),
		Profile:    character.ProfilePrompt,
		JobsModel:  jobsModel,
		DayContext: daily.DayContext(db),
		Settings:   func(ctx context.Context) runner.Settings { return runner.LoadSettings(ctx, db) },
		Now:        runner.Now,
		Location:   runner.TimeZone(),
		BeforeTurn: func(ctx context.Context) { backup.Maybe(ctx, runner.Now()) },
	})

	settings := func(ctx context.Context) runner.Settings { return runner.LoadSettings(ctx, db) }
	// The daily agent, read on every use: it can be installed and uninstalled
	// while the app runs.
	dailyAgent := func() (runner.Character, bool) {
		c, ok := chars.Daily()
		if !ok {
			return runner.Character{}, false
		}
		provider, model, _ := character.ResolveModel(c, "") // "" is always the default: no error
		return character.ToAssistant(c, provider, model), true
	}
	// The day close always runs: it keeps every character's memory.
	closer := &runner.Closer{
		Store: db, Runner: turns, Setting: settings, MemoryEnabled: chars.MemoryEnabled,
		Before: func(ctx context.Context, now time.Time) { backup.Maybe(ctx, now) },
	}
	engine := &daily.Engine{Store: db, Runner: turns, Now: runner.Now, Setting: settings, Daily: dailyAgent}

	mux := http.NewServeMux()
	server.New(chars, db, turns, engine, closer).Routes(mux)
	(&daily.API{Store: db, Daily: dailyAgent, Now: runner.Now, Setting: settings}).Routes(mux)

	if os.Getenv("DEV") != "" {
		// `make dev` proxies the UI to Vite so edits hot-reload at one URL;
		// the last `make web` build answers while Vite is restarting.
		target, err := url.Parse(envOr("VITE_URL", "http://127.0.0.1:5175"))
		if err != nil {
			log.Fatalf("VITE_URL: %v", err)
		}
		mux.Handle("GET /", devUI(target, http.FileServerFS(os.DirFS("web"))))
	} else {
		web, _ := fs.Sub(webFS, "web")
		mux.Handle("GET /", http.FileServerFS(web))
	}

	addr := envOr("ADDR", "127.0.0.1:8080") // localhost only: there is no auth, anyone who can reach it spends your quota
	log.Printf("listening on http://%s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

// devUI hands the UI to the Vite dev server, which is what makes a saved .vue
// file show up without a rebuild, and falls back to the last built web/ while
// Vite is down or restarting.
func devUI(target *url.URL, fallback http.Handler) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("dev ui: vite at %s: %v (serving web/)", target, err)
		fallback.ServeHTTP(w, r)
	}
	return proxy
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// loadDotEnv sets KEY=VALUE lines from path; real env vars win.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}

	defer func() {
		err := f.Close()
		if err != nil {
			return
		}
	}()

	s := bufio.NewScanner(f)
	if s.Err() != nil {
		return
	}
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		k = strings.TrimSpace(k)
		if os.Getenv(k) == "" {
			err = os.Setenv(k, strings.Trim(strings.TrimSpace(v), `"'`))
			if err != nil {
				return
			}
		}
	}
}

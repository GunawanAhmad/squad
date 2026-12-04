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
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"squad/daily"
	"strings"
	"syscall"
	"time"

	"squad/agents"
	"squad/backup"
	"squad/board"
	"squad/character"
	"squad/coding"
	"squad/httpx"
	"squad/llm"
	"squad/llm/acp"
	"squad/projects"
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
	coding.Register(r)
	return r
}()

func main() {
	loadDotEnv(".env")
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is not set (see .env.example)")
	}

	builtin, err := agents.Builtin[character.Character]()
	if err != nil {
		log.Fatal(err)
	}
	starters, err := agents.Starters[character.Character]()
	if err != nil {
		log.Fatal(err)
	}
	// Every shipped agent together must still be a valid roster.
	if err := character.Validate(append(slices.Clone(builtin), starters...), toolRegistry); err != nil {
		log.Fatal(err)
	}

	// A preset naming an unknown ability fails here, not in the form.
	presets, err := agents.Jobs[character.JobPreset]()
	if err != nil {
		log.Fatal(err)
	}
	if _, err := character.ExpandJobs(presets); err != nil {
		log.Fatal(err)
	}

	db, err := store.Open(context.Background(), dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if err := character.SeedStarters(context.Background(), starters, db); err != nil {
		log.Fatal(err)
	}
	chars, err := character.Load(context.Background(), builtin, toolRegistry, db)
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
	// agents get no app environment, only PATH and HOME.
	home, err := filepath.Abs("agent-home")
	if err != nil {
		log.Fatal(err)
	}
	agentSet, err := acp.Open(home)
	if err != nil {
		log.Fatal(err)
	}
	// An agent turned off on the Models screen is never asked for models.
	agentSet.Catalog.Off = func(agent string) bool {
		return runner.LoadSettings(context.Background(), db).AgentOff(agent)
	}
	// Detection fills the catalog in the background: turns never wait for it.
	go agentSet.Catalog.Refresh(context.Background())
	if os.Getenv("OPENCODE_API_KEY") != "" {
		log.Printf("OPENCODE_API_KEY is no longer used: run HOME=%s opencode auth login and pick OpenCode Go",
			filepath.Join(home, "opencode"))
	}

	backup := backup.New(backup.Dir)
	turns := runner.New(runner.Config{
		Store:      db,
		Tools:      toolRegistry,
		Models:     agentSet.Models(),
		DB:         db,
		Embedder:   embedder,
		Memory:     character.Memory(chars, db),
		Profile:    character.ProfilePrompt,
		Available:  func() []string { return agentSet.Catalog.Snapshot().IDs() },
		DayContext: daily.DayContext(db),
		Settings:   func(ctx context.Context) runner.Settings { return runner.LoadSettings(ctx, db) },
		Now:        runner.Now,
		Location:   runner.TimeZone(),
		BeforeTurn: func(ctx context.Context) { backup.Maybe(ctx, runner.Now()) },
	})

	settings := func(ctx context.Context) runner.Settings { return runner.LoadSettings(ctx, db) }
	// The daily agent, read on every use: it can be created, edited or
	// deleted while the app runs.
	dailyAgent := func() (runner.Character, bool) {
		c, ok := chars.Daily()
		if !ok {
			return runner.Character{}, false
		}
		ids := agentSet.Catalog.Snapshot().IDs()
		set := runner.LoadSettings(context.Background(), db)
		provider, model, _ := character.ResolveModel(c, "", ids, runner.DefaultModel(ids, set.DefaultModel))
		return character.ToAssistant(c, provider, model), true
	}
	// The day close always runs: it keeps every character's memory.
	closer := &runner.Closer{
		Store: db, Runner: turns, Setting: settings, MemoryEnabled: chars.MemoryEnabled,
		Before: func(ctx context.Context, now time.Time) { backup.Maybe(ctx, now) },
	}
	engine := &daily.Engine{Store: db, Runner: turns, Now: runner.Now, Setting: settings, Daily: dailyAgent}

	// Coding tasks: each open task gets its own agent process, run like the
	// user's terminal, sessions resumed across turns.
	userHome, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	opencodeBin := ""
	if p, err := exec.LookPath("opencode"); err == nil {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			opencodeBin = real
		}
	}
	launcher := coding.Launcher{
		UserHome: userHome, UserEnv: os.Environ(), OpenCode: opencodeBin,
		ClaudeACP: filepath.Join(home, "npm", "node_modules", ".bin", "claude-agent-acp"),
		Tools:     agentSet.Tools,
	}
	codingEngine := &coding.Engine{
		Store: db, Runner: turns, Tools: toolRegistry, NewAgent: launcher.NewAgent,
		ShadowDir: filepath.Join(home, "shadow"), IdleStop: 15 * time.Minute,
	}
	if err := codingEngine.Recover(context.Background()); err != nil {
		log.Printf("coding: recovering open tasks: %v", err)
	}
	go func() {
		for now := range time.Tick(time.Minute) {
			codingEngine.Reap(now)
		}
	}()

	// The agents are children of this process, each in its own process group,
	// so `dev` and Ctrl+C do not reach them: stop them here.
	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stopping
		codingEngine.Shutdown()
		_ = agentSet.Close()
		os.Exit(0)
	}()

	// The board starts a card's coding task and is told whenever a task ends.
	boardEngine := &board.Engine{Store: db, Roster: chars}
	mux := http.NewServeMux()
	api := server.New(chars, db, turns, engine, closer, agentSet.Catalog)
	api.SetCoding(codingEngine)
	api.SetBoard(boardEngine)
	boardEngine.RunTask = api.RunCardTask
	boardEngine.RunCard = api.RunCard
	api.SetCardDiff(codingEngine.CardDiff)
	codingEngine.OnEnd = func(ctx context.Context, task store.CodeTask) {
		if err := boardEngine.TaskEnded(ctx, task.ID); err != nil {
			log.Printf("board: task %d ended: %v", task.ID, err)
		}
	}
	if err := boardEngine.RecoverRuns(context.Background()); err != nil {
		log.Printf("board: recovering card runs: %v", err)
	}
	if err := boardEngine.RecoverWorking(context.Background()); err != nil {
		log.Printf("board: recovering working cards: %v", err)
	}
	go func() {
		if err := boardEngine.Reconcile(context.Background()); err != nil {
			log.Printf("board: startup reconcile: %v", err)
		}
	}()
	api.Routes(mux)
	(&coding.API{Store: db, Engine: codingEngine, Status: launcher.Status}).Routes(mux)
	(&projects.API{
		Store: db, Roster: chars, Tasks: codingEngine, Board: boardEngine,
		TaskRunning: func(id int64) bool { _, running := codingEngine.Running(id); return running },
		Home:        userHome, AgentHome: home,
	}).Routes(mux)
	(&daily.API{Store: db, Daily: dailyAgent, Now: runner.Now, Setting: settings}).Routes(mux)

	if os.Getenv("DEV") != "" {
		// `make dev` proxies the UI to Vite so edits hot-reload at one URL;
		// the last `make web` build answers while Vite is restarting.
		target, err := url.Parse(envOr("VITE_URL", "http://127.0.0.1:5175"))
		if err != nil {
			log.Fatalf("VITE_URL: %v", err)
		}
		mux.Handle("GET /", devUI(target, spa(os.DirFS("web"))))
	} else {
		web, _ := fs.Sub(webFS, "web")
		mux.Handle("GET /", spa(web))
	}

	addr := envOr("ADDR", "127.0.0.1:8080") // localhost only: there is no auth, anyone who can reach it spends your quota
	log.Printf("listening on http://%s", addr)
	// No login: loopback hosts only, and writes only from the app's own page.
	log.Fatal(http.ListenAndServe(addr, httpx.LocalOnly(mux)))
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

// spa serves the built UI. A page path such as /ria/42 is no file, so it gets
// index.html and the app routes it; a missing file or API path stays a 404.
func spa(web fs.FS) http.Handler {
	files := http.FileServerFS(web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(r.URL.Path)
		if p != "/" && !strings.HasPrefix(p, "/api/") && path.Ext(p) == "" {
			if _, err := fs.Stat(web, p[1:]); err != nil {
				http.ServeFileFS(w, r, web, "index.html")
				return
			}
		}
		files.ServeHTTP(w, r)
	})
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

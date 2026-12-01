package acp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"squad/llm"
)

// CallFunc runs one tool call for a turn; isError marks a failed call.
type CallFunc func(ctx context.Context, name, args string) (text string, isError bool)

// ToolServer is the app's MCP server: one listener on loopback, one bearer
// token per turn. The token decides which tools the agent sees and where its
// calls go; it stops working when Stream returns and calls revoke.
type ToolServer struct {
	ln  net.Listener
	srv *http.Server
	url string

	mu    sync.RWMutex
	turns map[string]*turnTools
}

// turnTools is what one turn's token maps to.
type turnTools struct {
	specs []llm.ToolSpec
	call  CallFunc
}

// turnKey carries the turn through the HTTP request into getServer.
type turnKey struct{}

// NewToolServer listens on a random free loopback port and serves MCP at
// /mcp. It is never mounted on the app's main mux: the agents reach it
// directly, and only with a turn's token.
func NewToolServer() (*ToolServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &ToolServer{
		ln:    ln,
		url:   "http://" + ln.Addr().String() + "/mcp",
		turns: map[string]*turnTools{},
	}

	mcpHandler := mcp.NewStreamableHTTPHandler(s.server, &mcp.StreamableHTTPOptions{
		Stateless: true, // one request per session: nothing outlives the turn
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.authorize(mcpHandler))
	s.srv = &http.Server{Handler: mux}
	go func() {
		// Serve returns http.ErrServerClosed after Close; nothing else to do.
		_ = s.srv.Serve(ln)
	}()
	return s, nil
}

// URL is the endpoint an agent's MCP client connects to.
func (s *ToolServer) URL() string { return s.url }

// Register starts a turn: its tools, where calls go, and a fresh token. The
// caller must call revoke when the turn ends; an unknown or revoked token gets
// a 401 and no tool list.
func (s *ToolServer) Register(specs []llm.ToolSpec, call CallFunc) (token string, revoke func()) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand does not fail on Linux; a token is still needed.
		panic(err)
	}
	token = hex.EncodeToString(buf)
	s.mu.Lock()
	s.turns[token] = &turnTools{specs: specs, call: call}
	s.mu.Unlock()

	var once sync.Once
	return token, func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.turns, token)
			s.mu.Unlock()
		})
	}
}

// authorize checks the bearer token and hands the turn to getServer.
func (s *ToolServer) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			http.Error(w, "missing bearer token", http.StatusUnauthorized)
			return
		}
		s.mu.RLock()
		turn := s.turns[token]
		s.mu.RUnlock()
		if turn == nil {
			http.Error(w, "unknown bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), turnKey{}, turn)))
	})
}

// server builds the MCP server for one request: exactly the turn's tools, and
// the MCP server's name is the prefix Claude and OpenCode show the model.
func (s *ToolServer) server(r *http.Request) *mcp.Server {
	turn, _ := r.Context().Value(turnKey{}).(*turnTools)
	if turn == nil {
		return nil
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "squad", Version: "1"}, nil)
	for _, spec := range turn.specs {
		server.AddTool(&mcp.Tool{
			Name:        spec.Name,
			Description: spec.Description,
			InputSchema: spec.Parameters,
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			text, isError := turn.call(ctx, req.Params.Name, string(req.Params.Arguments))
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: text}},
				IsError: isError,
			}, nil
		})
	}
	return server
}

// Close stops the listener and forgets every token.
func (s *ToolServer) Close() error {
	s.mu.Lock()
	s.turns = map[string]*turnTools{}
	s.mu.Unlock()
	return s.srv.Close()
}

func bearerToken(r *http.Request) (string, bool) {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) < len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	token := strings.TrimSpace(h[len(prefix):])
	return token, token != ""
}

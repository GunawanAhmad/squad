package server

import (
	"context"
	"log"
	"net/http"
	"sync"

	"squad/runner"
)

// liveTurns are the chat and room turns running now, by key ("conv:<id>",
// "room:<id>"). A turn outlives the request that started it, so Stop ends it
// and a reopened page can see it is still going. The zero value is ready.
type liveTurns struct {
	mu sync.Mutex
	m  map[string]*liveTurn
}

type liveTurn struct {
	key    string
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// start registers a turn under key, or reports false if one is running.
func (t *liveTurns) start(key string, r *http.Request) (*liveTurn, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, busy := t.m[key]; busy {
		return nil, false
	}
	if t.m == nil {
		t.m = map[string]*liveTurn{}
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	lt := &liveTurn{key: key, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	t.m[key] = lt
	return lt, true
}

func (t *liveTurns) end(lt *liveTurn) {
	t.mu.Lock()
	delete(t.m, lt.key)
	t.mu.Unlock()
	lt.cancel()
	close(lt.done)
}

func (t *liveTurns) running(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.m[key]
	return ok
}

// stop cancels the turn under key and waits until it has ended (or the
// caller gives up), so a send right after Stop is not refused as busy.
func (t *liveTurns) stop(ctx context.Context, key string) {
	t.mu.Lock()
	lt := t.m[key]
	t.mu.Unlock()
	if lt == nil {
		return
	}
	lt.cancel()
	select {
	case <-lt.done:
	case <-ctx.Done():
	}
}

// detachedTurn runs a turn that doesn't belong to its request: leaving or
// reloading the page only ends the stream, and the turn runs on until it
// finishes or Stop cancels it. run returns the "done" event to send.
func (s *Server) detachedTurn(r *http.Request, stream *ndjsonStream, lt *liveTurn, run func(ctx context.Context, emit func(runner.Event)) (any, error)) {
	relay := &relay{to: stream.event}
	type result struct {
		done    any
		err     error
		stopped bool
	}
	out := make(chan result, 1)
	go func() {
		done, err := run(lt.ctx, relay.send)
		stopped := lt.ctx.Err() != nil
		if err != nil && !stopped {
			log.Printf("%s: %v", lt.key, err)
		}
		s.turns.end(lt) // before the stream hears "done", so the next send isn't refused
		out <- result{done, err, stopped}
	}()
	select {
	case res := <-out:
		if res.err != nil {
			if !res.stopped {
				stream.send(runner.Event{Type: "error", Message: res.err.Error()})
			}
			return
		}
		stream.send(res.done)
	case <-r.Context().Done():
		relay.detach()
	}
}

func (s *Server) handleStopConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !conversationIDRe.MatchString(id) {
		http.Error(w, "bad conversation id", http.StatusBadRequest)
		return
	}
	s.turns.stop(r.Context(), "conv:"+id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleStopRoom(w http.ResponseWriter, r *http.Request) {
	room, ok := s.room(w, r)
	if !ok {
		return
	}
	s.turns.stop(r.Context(), "room:"+room.ID)
	w.WriteHeader(http.StatusNoContent)
}

package acp

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stubDetector is a scripted agent for the catalog tests.
type stubDetector struct {
	name   string
	status AgentStatus
	models []ModelInfo

	blocked   bool
	started   chan struct{} // one value per Detect call
	release   chan struct{} // closed to let a blocked Detect return
	ignoreCtx bool          // block past the context, like a hung agent

	calls atomic.Int32
}

func (d *stubDetector) Name() string { return d.name }

func (d *stubDetector) Detect(ctx context.Context) (AgentStatus, []ModelInfo) {
	d.calls.Add(1)
	if d.started != nil {
		d.started <- struct{}{}
	}
	if d.blocked {
		if d.ignoreCtx {
			<-d.release
		} else {
			select {
			case <-d.release:
			case <-ctx.Done():
				return AgentStatus{Agent: d.name, Status: "error", Detail: ctx.Err().Error()}, nil
			}
		}
	}
	return d.status, d.models
}

func TestCatalogOrder(t *testing.T) {
	a := &stubDetector{name: "claude", status: AgentStatus{Agent: "claude", Status: "ok"},
		models: []ModelInfo{{ID: "claude/opus", Name: "Opus", Agent: "claude"}}}
	b := &stubDetector{name: "opencode", status: AgentStatus{Agent: "opencode", Status: "ok"},
		models: []ModelInfo{
			{ID: "opencode-go/x", Name: "X", Agent: "opencode"},
			{ID: "openrouter/y", Name: "Y", Agent: "opencode"},
		}}
	c := NewCatalog(a, b)

	snap := c.Refresh(context.Background())
	if got, want := snap.IDs(), []string{"claude/opus", "opencode-go/x", "openrouter/y"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("IDs() = %v, want %v", got, want)
	}
	if len(snap.Agents) != 2 || snap.Agents[0].Agent != "claude" || snap.Agents[1].Agent != "opencode" {
		t.Fatalf("agents = %+v, want A then B", snap.Agents)
	}
	if snap.DetectedAt.IsZero() {
		t.Fatal("DetectedAt is zero after a refresh")
	}
}

func TestCatalogSharesRun(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	a := &stubDetector{name: "claude", status: AgentStatus{Agent: "claude", Status: "ok"},
		models: []ModelInfo{{ID: "claude/opus", Agent: "claude"}}, blocked: true, started: started, release: release}
	b := &stubDetector{name: "opencode", status: AgentStatus{Agent: "opencode", Status: "ok"},
		models: []ModelInfo{{ID: "opencode-go/x", Agent: "opencode"}}, blocked: true, started: started, release: release}
	c := NewCatalog(a, b)

	var wg sync.WaitGroup
	var shared Snapshot
	wg.Add(1)
	go func() {
		defer wg.Done()
		shared = c.Refresh(context.Background())
	}()
	<-started
	<-started

	// The first refresh is in flight; this one must wait for it, not start
	// another detection run. Release only once the second call is waiting.
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(release)
	}()
	second := c.Refresh(context.Background())
	wg.Wait()

	if got := a.calls.Load(); got != 1 {
		t.Fatalf("detector A ran %d times, want 1", got)
	}
	if got := b.calls.Load(); got != 1 {
		t.Fatalf("detector B ran %d times, want 1", got)
	}
	if !reflect.DeepEqual(second, shared) {
		t.Fatalf("the two callers got different snapshots:\n%+v\n%+v", shared, second)
	}
}

func TestCatalogSlowAgent(t *testing.T) {
	a := &stubDetector{name: "claude", status: AgentStatus{Agent: "claude", Status: "ok"},
		blocked: true, release: make(chan struct{})}
	b := &stubDetector{name: "opencode", status: AgentStatus{Agent: "opencode", Status: "ok"},
		models: []ModelInfo{{ID: "opencode-go/x", Name: "X", Agent: "opencode"}}}
	c := NewCatalog(a, b)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	snap := c.Refresh(ctx)

	if len(snap.Models) != 1 || snap.Models[0].ID != "opencode-go/x" {
		t.Fatalf("models = %+v, want the fast agent's model", snap.Models)
	}
	if len(snap.Agents) != 2 || snap.Agents[0].Status != "error" {
		t.Fatalf("agents = %+v, want A as an error", snap.Agents)
	}
	if snap.Agents[0].Detail == "" {
		t.Fatalf("slow agent detail is empty: %+v", snap.Agents[0])
	}
	if snap.Agents[1].Status != "ok" {
		t.Fatalf("fast agent = %+v, want ok", snap.Agents[1])
	}
}

func TestCatalogEmptyBeforeRun(t *testing.T) {
	c := NewCatalog()
	snap := c.Snapshot()
	if len(snap.Models) != 0 || len(snap.Agents) != 0 {
		t.Fatalf("snapshot before the first run = %+v", snap)
	}
	if !snap.DetectedAt.IsZero() {
		t.Fatalf("DetectedAt = %v, want zero", snap.DetectedAt)
	}
}

func TestModelName(t *testing.T) {
	m := newModel(claudeFlavor, Config{Home: t.TempDir()})
	if m.Name() != "claude" {
		t.Fatalf("Name() = %q", m.Name())
	}
}

// An agent turned off is never asked, so its process never starts, and it
// offers no models.
func TestCatalogSkipsOffAgent(t *testing.T) {
	a := &stubDetector{name: "claude", status: AgentStatus{Agent: "claude", Status: "ok"},
		models: []ModelInfo{{ID: "claude/opus", Name: "Opus", Agent: "claude"}}}
	b := &stubDetector{name: "opencode", status: AgentStatus{Agent: "opencode", Status: "ok"},
		models: []ModelInfo{{ID: "opencode-go/x", Name: "X", Agent: "opencode"}}}
	c := NewCatalog(a, b)
	c.Off = func(agent string) bool { return agent == "claude" }

	snap := c.Refresh(context.Background())
	if a.calls.Load() != 0 {
		t.Fatalf("the off agent was asked %d times", a.calls.Load())
	}
	if got, want := snap.IDs(), []string{"opencode-go/x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("IDs() = %v, want %v", got, want)
	}
	if snap.Agents[0].Agent != "claude" || snap.Agents[0].Status != "disabled" || snap.Agents[1].Status != "ok" {
		t.Fatalf("agents = %+v, want claude disabled then opencode ok", snap.Agents)
	}
}

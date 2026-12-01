package acp

import (
	"context"
	"sync"
	"time"
)

// Detector is one agent the catalog asks for its models.
type Detector interface {
	Name() string
	Detect(ctx context.Context) (AgentStatus, []ModelInfo)
}

// Snapshot is what the catalog knows: each agent's status, every model any of
// them offers (Claude's first), and when the last detection run ended.
type Snapshot struct {
	Agents     []AgentStatus
	Models     []ModelInfo
	DetectedAt time.Time // zero until the first run ends
}

// IDs lists the models as picker ids, in catalog order.
func (s Snapshot) IDs() []string {
	ids := make([]string, 0, len(s.Models))
	for _, m := range s.Models {
		ids = append(ids, m.ID)
	}
	return ids
}

// Catalog holds the agents' detection results. A refresh pressed twice, or
// during the startup run, shares the one run already in flight, so no extra
// sessions are opened.
type Catalog struct {
	agents []Detector
	// Off reports an agent the user turned off: it is not asked, so no
	// process starts, and it offers no models. Set it before the first run.
	Off func(agent string) bool

	mu       sync.Mutex
	snap     Snapshot
	inflight chan struct{} // closed when the running refresh ends
}

// NewCatalog builds a catalog over these agents, in this order.
func NewCatalog(agents ...Detector) *Catalog {
	return &Catalog{agents: agents}
}

// Refresh asks every agent for its models, concurrently, and stores the
// result. Callers during a run wait for that run and share its snapshot.
func (c *Catalog) Refresh(ctx context.Context) Snapshot {
	c.mu.Lock()
	if c.inflight != nil {
		running := c.inflight
		c.mu.Unlock()
		<-running
		return c.Snapshot()
	}
	done := make(chan struct{})
	c.inflight = done
	c.mu.Unlock()

	snap := c.detect(ctx)

	c.mu.Lock()
	c.snap = snap
	c.inflight = nil
	close(done)
	c.mu.Unlock()
	return copySnapshot(snap)
}

// Snapshot is the last result; zero before the first run.
func (c *Catalog) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return copySnapshot(c.snap)
}

func copySnapshot(s Snapshot) Snapshot {
	s.Agents = append([]AgentStatus(nil), s.Agents...)
	s.Models = append([]ModelInfo(nil), s.Models...)
	return s
}

// detectOut is one detector's answer on its way back to the run.
type detectOut struct {
	index  int
	status AgentStatus
	models []ModelInfo
}

// detect runs the detectors concurrently. The context is passed through; the
// 30 second limit lives in Detect. An agent still running when the context
// ends is reported as an error and no longer waited for, so one hung agent
// cannot hide the other's models.
func (c *Catalog) detect(ctx context.Context) Snapshot {
	n := len(c.agents)
	statuses := make([]AgentStatus, n)
	models := make([][]ModelInfo, n)
	filled := make([]bool, n)
	out := make(chan detectOut, n)
	for i, d := range c.agents {
		if c.Off != nil && c.Off(d.Name()) {
			out <- detectOut{index: i, status: AgentStatus{Agent: d.Name(), Status: "disabled"}}
			continue
		}
		go func() {
			st, ms := d.Detect(ctx)
			out <- detectOut{index: i, status: st, models: ms}
		}()
	}

	for pending := n; pending > 0; {
		select {
		case r := <-out:
			statuses[r.index], models[r.index], filled[r.index] = r.status, r.models, true
			pending--
		case <-ctx.Done():
			// Take what is already there, then give up on the rest.
		drain:
			for {
				select {
				case r := <-out:
					if !filled[r.index] {
						statuses[r.index], models[r.index], filled[r.index] = r.status, r.models, true
					}
				default:
					break drain
				}
			}
			for i := range c.agents {
				if !filled[i] {
					statuses[i] = AgentStatus{Agent: c.agents[i].Name(), Status: "error", Detail: ctx.Err().Error()}
					filled[i] = true
				}
			}
			pending = 0
		}
	}

	snap := Snapshot{DetectedAt: time.Now()}
	for i := range c.agents {
		snap.Agents = append(snap.Agents, statuses[i])
		snap.Models = append(snap.Models, models[i]...)
	}
	return snap
}

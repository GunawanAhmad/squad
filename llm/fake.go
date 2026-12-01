package llm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Fake is a scripted Model for tests. It is intentionally in the normal
// package so the store/assistant tests can use it without a build tag.
type FakeStep struct {
	Text      string
	ToolCalls []ToolCall
	// Exec are tool calls the fake makes itself through req.Exec, before it
	// streams Text: the agent-side path (preamble, call) without ACP.
	Exec      []FakeExec
	Reasoning string
	Usage     Usage
	Err       error
	// Block waits for the context to end before returning its Err, to test
	// cancellation and to keep a turn in flight for lock tests.
	Block bool
	// Delay simulates a slow model call (lock tests).
	Delay time.Duration
	// Started, when set, receives one value when Stream begins.
	Started chan<- struct{}
}

// FakeExec is one tool call the fake makes through req.Exec.
type FakeExec struct {
	Preamble string
	Call     ToolCall
}

// FakeExecResult is what req.Exec returned for one FakeExec.
type FakeExecResult struct {
	Text string
	Err  error
}

type Fake struct {
	mu    sync.Mutex
	steps []FakeStep
	reqs  []Request
	execs []FakeExecResult
	// active/maxActive detect overlapping model calls (two turns on one thread).
	active    int
	maxActive int
}

// NewFake scripts the responses that will be returned in order.
func NewFake(steps ...FakeStep) *Fake { return &Fake{steps: steps} }

func (f *Fake) Stream(ctx context.Context, req Request, onText func(string)) (Response, error) {
	f.mu.Lock()
	if len(f.steps) == 0 {
		f.mu.Unlock()
		return Response{}, fmt.Errorf("fake: no scripted response for %q", req.Model)
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	f.reqs = append(f.reqs, req)
	f.active++
	if f.active > f.maxActive {
		f.maxActive = f.active
	}
	f.mu.Unlock()

	if step.Started != nil {
		step.Started <- struct{}{}
	}
	if step.Delay > 0 {
		select {
		case <-time.After(step.Delay):
		case <-ctx.Done():
			f.decrActive()
			return Response{}, ctx.Err()
		}
	}

	defer f.decrActive()

	if step.Block {
		<-ctx.Done()
		return Response{}, ctx.Err()
	}
	for _, e := range step.Exec {
		if req.Exec == nil {
			f.mu.Lock()
			f.execs = append(f.execs, FakeExecResult{Err: errors.New("fake: request has no Exec")})
			f.mu.Unlock()
			break
		}
		if e.Preamble != "" {
			onText(e.Preamble)
		}
		text, err := req.Exec(ctx, e.Preamble, e.Call)
		f.mu.Lock()
		f.execs = append(f.execs, FakeExecResult{Text: text, Err: err})
		f.mu.Unlock()
		if errors.Is(err, ErrStepLimit) {
			break // the step cap ended the agent's work
		}
	}
	if step.Text != "" {
		onText(step.Text)
	}
	if step.Err != nil {
		return Response{}, step.Err
	}
	return Response{Text: step.Text, ToolCalls: step.ToolCalls, Reasoning: step.Reasoning, Usage: step.Usage}, nil
}

func (f *Fake) decrActive() {
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
}

// Requests returns a copy of the requests seen so far.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.reqs...)
}

// MaxActive is the largest number of overlapping Stream calls seen.
func (f *Fake) MaxActive() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxActive
}

// ExecResults returns what each scripted req.Exec call returned, in order.
func (f *Fake) ExecResults() []FakeExecResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeExecResult(nil), f.execs...)
}

// Remaining is how many scripted steps are left.
func (f *Fake) Remaining() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.steps)
}

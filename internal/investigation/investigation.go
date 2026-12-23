// Package investigation runs one read-only agent request without a person to
// approve changes, and records which checks support the answer.
package investigation

import (
	"context"
	"errors"
	"sync"
	"time"

	"mini-sre/internal/agent"
	"mini-sre/internal/session"
)

type Request struct {
	Question string
	Timeout  time.Duration
	// Deny optionally rejects a call before execution. Mutating tools are always denied.
	Deny func(agent.ToolCall) error
	// OnCheck optionally observes calls as they start; it may be called concurrently.
	OnCheck func(tool string)
}

// Check is one tool call requested by the model.
type Check struct {
	Tool      string
	Arguments string
	Output    string
	Err       error
	Denied    bool
}

type Result struct {
	Answer string
	Checks []Check
}

// ProbeSucceeded reports whether any check observed a host. Listing hosts does not.
func (r Result) ProbeSucceeded() bool {
	for _, check := range r.Checks {
		if check.Err == nil && check.Tool != "list_hosts" {
			return true
		}
	}
	return false
}

// ProbeFailed reports whether any probe failed or any call was denied.
func (r Result) ProbeFailed() bool {
	for _, check := range r.Checks {
		if check.Denied || (check.Err != nil && check.Tool != "list_hosts") {
			return true
		}
	}
	return false
}

// Run asks the question in s, which must not be used concurrently. On error the
// result still contains the checks collected so far, while s forgets the turn.
func Run(ctx context.Context, s *session.Session, req Request) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()

	declared, run := s.Tools, s.RunTool
	defer func() { s.Tools, s.RunTool = declared, run }()
	mutating := make(map[string]bool)
	allowed := make([]agent.Tool, 0, len(declared))
	for _, tool := range declared {
		if tool.Mutating {
			mutating[tool.Name] = true
			continue
		}
		allowed = append(allowed, tool)
	}
	s.Tools = allowed

	var mu sync.Mutex
	var checks []Check
	if run != nil {
		s.RunTool = func(ctx context.Context, call agent.ToolCall) (string, error) {
			mu.Lock()
			index := len(checks)
			checks = append(checks, Check{Tool: call.Name, Arguments: call.Arguments})
			mu.Unlock()
			if req.OnCheck != nil {
				req.OnCheck(call.Name)
			}
			var out string
			var err error
			if mutating[call.Name] {
				err = errors.New("investigation: mutating tools are forbidden")
			} else if req.Deny != nil {
				err = req.Deny(call)
			}
			denied := err != nil
			if !denied {
				out, err = run(ctx, call)
			}
			mu.Lock()
			checks[index].Output, checks[index].Err, checks[index].Denied = out, err, denied
			mu.Unlock()
			return out, err
		}
	}
	response, err := s.Ask(ctx, req.Question)
	// Ask waits for every tool call, so checks no longer change here.
	result := Result{Checks: checks}
	if err != nil {
		return result, err
	}
	result.Answer = response.Content
	return result, nil
}

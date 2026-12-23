package investigation

import (
	"context"
	"errors"
	"testing"
	"time"

	"mini-sre/internal/agent"
	"mini-sre/internal/session"
)

func TestRunDeniesCallsAndRestoresSession(t *testing.T) {
	turns, executed := 0, 0
	s := &session.Session{
		Tools: []agent.Tool{{Name: "change", Mutating: true}, {Name: "read"}, {Name: "save"}},
		Turn: func(_ context.Context, req agent.Request) (*agent.Response, error) {
			turns++
			for _, tool := range req.Tools {
				if tool.Name == "change" {
					t.Error("model sees a mutating tool")
				}
			}
			if turns == 1 {
				return &agent.Response{ToolCalls: []agent.ToolCall{
					{ID: "1", Name: "change"}, {ID: "2", Name: "read"}, {ID: "3", Name: "save"},
				}}, nil
			}
			return &agent.Response{Content: "done"}, nil
		},
		RunTool: func(_ context.Context, call agent.ToolCall) (string, error) {
			executed++
			if call.Name != "read" {
				t.Errorf("denied tool %q was executed", call.Name)
			}
			return "value", nil
		},
	}
	result, err := Run(context.Background(), s, Request{
		Question: "check", Timeout: time.Minute,
		Deny: func(call agent.ToolCall) error {
			if call.Name == "save" {
				return errors.New("no files")
			}
			return nil
		},
	})
	if err != nil || result.Answer != "done" || executed != 1 || len(result.Checks) != 3 {
		t.Fatalf("result=%+v err=%v executed=%d", result, err, executed)
	}
	if !result.ProbeSucceeded() || !result.ProbeFailed() {
		t.Fatalf("evidence was misreported: %+v", result.Checks)
	}
	if len(s.Tools) != 3 {
		t.Fatal("session tools were not restored")
	}
}

func TestRunKeepsObservationsOnTimeout(t *testing.T) {
	turns := 0
	s := &session.Session{
		Tools: []agent.Tool{{Name: "read"}},
		Turn: func(ctx context.Context, _ agent.Request) (*agent.Response, error) {
			turns++
			if turns == 1 {
				return &agent.Response{ToolCalls: []agent.ToolCall{{ID: "1", Name: "read"}}}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		RunTool: func(context.Context, agent.ToolCall) (string, error) { return "value", nil },
	}
	result, err := Run(context.Background(), s, Request{Question: "check", Timeout: 50 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || len(result.Checks) != 1 || result.Checks[0].Output != "value" {
		t.Fatalf("observations were lost: %+v, %v", result, err)
	}
	if len(s.History) != 1 {
		t.Fatal("failed turn stayed in history")
	}
}

func TestListingHostsIsNotEvidence(t *testing.T) {
	listed := Result{Checks: []Check{{Tool: "list_hosts"}}}
	if listed.ProbeSucceeded() || listed.ProbeFailed() {
		t.Fatal("host listing counted as a probe")
	}
	denied := Result{Checks: []Check{{Tool: "list_hosts", Err: errors.New("revoked"), Denied: true}}}
	if !denied.ProbeFailed() {
		t.Fatal("denied call was ignored")
	}
}

package mcp

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"mini-sre/internal/agent"
	"mini-sre/internal/config"
	"mini-sre/internal/session"
)

func TestAuditLogShowsChecksWithoutSecrets(t *testing.T) {
	s, server, cfg := testServer(t, func() *session.Session {
		return &session.Session{
			Tools: []agent.Tool{{Name: "read_file"}},
			Turn: func(_ context.Context, req agent.Request) (*agent.Response, error) {
				if req.Messages[len(req.Messages)-1].Role == agent.RoleUser {
					return &agent.Response{ToolCalls: []agent.ToolCall{{ID: "1", Name: "read_file", Arguments: `{"path":"/etc/app.conf"}`}}}, nil
				}
				return &agent.Response{Content: "done"}, nil
			},
			RunTool: func(context.Context, agent.ToolCall) (string, error) { return "content", nil },
		}
	})
	cfg.Hosts = map[string]config.Host{"web": {Password: "known-secret"}}
	var logs bytes.Buffer
	s.log = log.New(&logs, "", 0)
	text, _, _ := ask(t, server.URL, "use known-secret or token=hunter2\nforged line", "")
	server.Close() // Waits for the handler before the log is read.
	out := logs.String()
	id := dialogID(t, text)
	for _, want := range []string{
		"question remote=127.0.0.1:", "dialog=" + id, "[redacted]",
		`tool="read_file" status=ok args="{\"path\":\"/etc/app.conf\"}"`, "checks=1 failed=false",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "known-secret") || strings.Contains(out, "hunter2") || strings.Contains(out, "\nforged") {
		t.Errorf("unsafe log:\n%s", out)
	}
}

func TestLoginFailuresAreLoggedWithoutFlooding(t *testing.T) {
	s, _, _ := testServer(t, func() *session.Session { return &session.Session{} })
	var logs bytes.Buffer
	s.log = log.New(&logs, "", 0)
	request := &http.Request{RemoteAddr: "192.0.2.1:5"}
	now := time.Now()
	for range 100 {
		s.logLoginFailure(request, now)
	}
	s.logLoginFailure(request, now.Add(loginLogInterval))
	want := "unauthorized remote=192.0.2.1:5 suppressed=0\nunauthorized remote=192.0.2.1:5 suppressed=99\n"
	if logs.String() != want {
		t.Fatalf("log = %q", logs.String())
	}
}

func TestDialogHistoryIsLimited(t *testing.T) {
	d := newDialogs(func() *session.Session {
		return &session.Session{Turn: func(context.Context, agent.Request) (*agent.Response, error) {
			return &agent.Response{Content: "answer"}, nil
		}}
	})
	item, err := d.acquire("")
	if err != nil {
		t.Fatal(err)
	}
	for range maxDialogTurns + 5 {
		if _, err := item.session.Ask(context.Background(), "question"); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := len(item.session.History), 1+2*maxDialogTurns; got != want {
		t.Fatalf("history has %d messages, want %d", got, want)
	}
}

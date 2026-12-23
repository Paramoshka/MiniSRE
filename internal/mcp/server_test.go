package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"mini-sre/internal/agent"
	"mini-sre/internal/config"
	"mini-sre/internal/session"
)

func testServer(t *testing.T, newSession func() *session.Session) (*Server, *httptest.Server, *config.Config) {
	t.Helper()
	cfg := &config.Config{Language: "en"}
	cfg.MCP.BasicAuth.Username, cfg.MCP.BasicAuth.Password = "agent", "pass"
	s := New(func() config.Config { return *cfg }, newSession, "test", io.Discard)
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return s, server, cfg
}

func post(t *testing.T, url, body string, edit func(*http.Request)) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+endpoint, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("agent", "pass")
	if edit != nil {
		edit(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

// ask returns the answer text, its error flag and the raw event stream.
func ask(t *testing.T, url, question, dialog string) (string, bool, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{
			"name": "ask_sre", "arguments": map[string]string{"question": question, "dialog": dialog},
			"_meta": map[string]any{"progressToken": "p1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, raw := post(t, url, string(body), nil)
	if status != http.StatusOK {
		t.Fatalf("status=%d body=%s", status, raw)
	}
	message := raw
	if index := strings.LastIndex(raw, "data: "); index >= 0 {
		message = raw[index+len("data: "):]
	}
	var response struct {
		ID     int        `json:"id"`
		Result toolResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(message), &response); err != nil || response.ID != 7 || len(response.Result.Content) != 1 {
		t.Fatalf("invalid response %q: %v", raw, err)
	}
	return response.Result.Content[0].Text, response.Result.IsError, raw
}

func dialogID(t *testing.T, text string) string {
	t.Helper()
	match := regexp.MustCompile(`^dialog: (\S+)`).FindStringSubmatch(text)
	if match == nil {
		t.Fatalf("answer has no dialog ID: %q", text)
	}
	return match[1]
}

func TestAccessAndProtocol(t *testing.T) {
	_, server, cfg := testServer(t, func() *session.Session { return &session.Session{} })
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for name, tc := range map[string]struct {
		body string
		edit func(*http.Request)
		want int
	}{
		"valid":          {ping, nil, 200},
		"no credentials": {ping, func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		"wrong password": {ping, func(r *http.Request) { r.SetBasicAuth("agent", "wrong") }, 401},
		"foreign origin": {ping, func(r *http.Request) { r.Header.Set("Origin", "https://example.com") }, 403},
		"other path":     {ping, func(r *http.Request) { r.URL.Path = "/" }, 404},
		"stream request": {ping, func(r *http.Request) { r.Method = http.MethodGet }, 405},
		"notification":   {`{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil, 202},
		"malformed":      {`{`, nil, 400},
	} {
		if status, body := post(t, server.URL, tc.body, tc.edit); status != tc.want {
			t.Errorf("%s: status=%d, want %d: %s", name, status, tc.want, body)
		}
	}

	// A plain-text rejection makes newer clients fall back to initialize.
	status, body := post(t, server.URL, ping, func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", "2026-07-28") })
	if status != 400 || json.Valid([]byte(body)) {
		t.Fatalf("newer protocol: %d %q", status, body)
	}
	for requested, want := range map[string]string{"2025-06-18": "2025-06-18", "2099-01-01": latestProtocol} {
		_, body := post(t, server.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+requested+`"}}`, nil)
		if !strings.Contains(body, `"protocolVersion":"`+want+`"`) {
			t.Errorf("requested %s: %s", requested, body)
		}
	}
	if _, body := post(t, server.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil); strings.Count(body, `"inputSchema"`) != 1 || !strings.Contains(body, `"ask_sre"`) {
		t.Fatalf("tools: %s", body)
	}

	cfg.MCP = config.MCP{}
	if status, _ := post(t, server.URL, ping, func(r *http.Request) { r.SetBasicAuth("", "") }); status != 401 {
		t.Fatalf("removed credentials left access open: %d", status)
	}
}

func TestDialogContinuesAndForbidsFiles(t *testing.T) {
	executed := 0
	_, server, _ := testServer(t, func() *session.Session {
		return &session.Session{
			Tools: []agent.Tool{{Name: "get_memory"}, {Name: "curl_http"}},
			Turn: func(_ context.Context, req agent.Request) (*agent.Response, error) {
				last := req.Messages[len(req.Messages)-1]
				if last.Role == agent.RoleUser && last.Content == "first" {
					return &agent.Response{ToolCalls: []agent.ToolCall{
						{ID: "1", Name: "get_memory", Arguments: "{}"},
						{ID: "2", Name: "curl_http", Arguments: `{"url":"http://localhost/a","download":true}`},
					}}, nil
				}
				for _, message := range req.Messages {
					if last.Content == "second" && message.Content == "first answer" {
						return &agent.Response{Content: "remembered"}, nil
					}
				}
				return &agent.Response{Content: "first answer"}, nil
			},
			RunTool: func(_ context.Context, call agent.ToolCall) (string, error) {
				executed++
				if call.Name != "get_memory" {
					t.Errorf("file-saving call %q was executed", call.Name)
				}
				return "available", nil
			},
		}
	})
	text, failed, raw := ask(t, server.URL, "first", "")
	if failed || executed != 1 || !strings.Contains(text, "first answer") ||
		!strings.Contains(text, "get_memory {}: ok") || !strings.Contains(text, "}: denied") {
		t.Fatalf("answer=%q failed=%t executed=%d", text, failed, executed)
	}
	if !strings.Contains(raw, "event: message") {
		t.Fatalf("answer was not streamed: %q", raw)
	}
	id := dialogID(t, text)
	if text, failed, _ := ask(t, server.URL, "second", id); failed || !strings.Contains(text, "remembered") || dialogID(t, text) != id {
		t.Fatalf("dialog lost its history: %q", text)
	}
	if text, failed, _ := ask(t, server.URL, "second", "missing"); !failed || !strings.Contains(text, "unknown or expired") {
		t.Fatalf("unknown dialog: %q", text)
	}
}

func TestTimeoutReturnsObservations(t *testing.T) {
	s, server, _ := testServer(t, func() *session.Session {
		return &session.Session{
			Tools: []agent.Tool{{Name: "get_memory"}},
			Turn: func(ctx context.Context, req agent.Request) (*agent.Response, error) {
				if req.Messages[len(req.Messages)-1].Role == agent.RoleUser {
					return &agent.Response{ToolCalls: []agent.ToolCall{{ID: "1", Name: "get_memory"}}}, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			},
			RunTool: func(context.Context, agent.ToolCall) (string, error) { return "available=1", nil },
		}
	})
	s.timeout, s.keepalive = 100*time.Millisecond, 10*time.Millisecond
	text, failed, raw := ask(t, server.URL, "check", "")
	if !failed || !strings.Contains(text, "ran out of time") || !strings.Contains(text, "available=1") {
		t.Fatalf("partial answer: %q", text)
	}
	if !strings.Contains(raw, "notifications/progress") {
		t.Fatalf("no progress while waiting: %q", raw)
	}
}

func TestDialogLimits(t *testing.T) {
	d := newDialogs(func() *session.Session { return &session.Session{} })
	now := time.Now()
	d.now = func() time.Time { return now }
	var active []*dialog
	for range maxActive {
		item, err := d.acquire("")
		if err != nil {
			t.Fatal(err)
		}
		active = append(active, item)
	}
	if _, err := d.acquire(active[0].id); err == nil {
		t.Fatal("busy dialog accepted a second question")
	}
	if _, err := d.acquire(""); err == nil {
		t.Fatal("active limit was ignored")
	}
	for _, item := range active {
		d.release(item)
	}
	for range maxDialogs * 2 {
		now = now.Add(time.Second)
		item, err := d.acquire("")
		if err != nil {
			t.Fatal(err)
		}
		d.release(item)
		active[0] = item
	}
	if len(d.byID) != maxDialogs {
		t.Fatalf("dialogs=%d", len(d.byID))
	}
	now = now.Add(dialogTTL + time.Second)
	if _, err := d.acquire(active[0].id); err == nil || len(d.byID) != 0 {
		t.Fatal("expired dialogs were kept")
	}
}

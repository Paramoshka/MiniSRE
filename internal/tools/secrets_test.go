package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mini-sre/internal/remote"
)

func TestMaskSecrets(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		// Settings.
		{"DB_PASSWORD=a&b;c d", "DB_PASSWORD=[redacted]"},
		{"DB_PWD2: qwerty", "DB_PWD2: [redacted]"},
		{"export PGPASSWORD='x y'", "export PGPASSWORD='[redacted]'"},
		{"  password: correct horse\n  user: bob", "  password: [redacted]\n  user: bob"},
		{"12:api_key = abc", "12:api_key = [redacted]"},
		{`{"apiKey": "a\"b", "port": 5}`, `{"apiKey": "[redacted]", "port": 5}`},
		{`{"token":{"password":"x"}}`, `{"token":{"password":"[redacted]"}}`},
		{"SECRET_KEY_BASE=abc", "SECRET_KEY_BASE=[redacted]"},
		{"password: hunter2 # required", "password: [redacted]"},
		{"# password: hunter2", "# password: [redacted]"},
		{"auth: {user: a, password: hunter2}", "auth: {user: a, password: [redacted]"},
		{"requirepass hunter2", "requirepass [redacted]"},
		{"- name: DB_PASSWORD\n  value: hunter2\n- name: X", "- name: DB_PASSWORD\n  value: [redacted]\n- name: X"},
		{`{"name":"DB_PASSWORD","value":"hunter2"}`, `{"name":"DB_PASSWORD","value":"[redacted]"}`},
		{"connect failed password=hunter2 host=db", "connect failed password=[redacted] host=db"},
		{"Authorization: 0123456789abcdef0123", "Authorization: [redacted]"},
		// Log messages keep their context.
		{`time=1 msg="login token=abc" level=info`, `time=1 msg="login token=[redacted]" level=info`},
		{`{"msg":"token=abc","level":"error"}`, `{"msg":"token=[redacted]","level":"error"}`},
		{`x "{\"password\":\"abc\",\"n\":1}"`, `x "{\"password\":\"[redacted]\",\"n\":1}"`},
		{"GET /a?token=abc&user=bob 200", "GET /a?token=[redacted]&user=bob 200"},
		{"run --password abc --port 5", "run --password [redacted] --port 5"},
		// Values recognized by format.
		{"postgres://user:p@ss@host/db", "postgres://user:[redacted]@host/db"},
		{"redis://:pass@host", "redis://:[redacted]@host"},
		{"Authorization: Basic YWJj", "Authorization: Basic [redacted]"},
		{`-H "Authorization: Bearer abc" -v`, `-H "Authorization: Bearer [redacted]" -v`},
		{"got eyJhbGciOiJI.eyJzdWIiOiIx.c2ln end", "got [redacted] end"},
		{"id AKIAIOSFODNN7EXAMPLE", "id [redacted]"},
		// Diagnostics stay readable.
		{"token_count: 5", "token_count: 5"},
		{"password_file: /run/secrets/db", "password_file: /run/secrets/db"},
		{"ssl_private_key=/etc/tls/a.pem", "ssl_private_key=/etc/tls/a.pem"},
		{"PWD=/srv/app", "PWD=/srv/app"},
		{"password=\nuser=bob", "password=\nuser=bob"},
		{"password: ${DB_PASSWORD}", "password: ${DB_PASSWORD}"},
		{"password: [redacted]", "password: [redacted]"},
		{"Failed password for root from 192.0.2.1 port 22", "Failed password for root from 192.0.2.1 port 22"},
		{"sre ALL=(root) NOPASSWD: /usr/bin/id", "sre ALL=(root) NOPASSWD: /usr/bin/id"},
		{"passwd:         files systemd", "passwd:         files systemd"},
		{"passwd: hunter2", "passwd: [redacted]"},
		{"password: authentication failed for user bob", "password: authentication failed for user bob"},
		{"sshd: password: authentication failed", "sshd: password: authentication failed"},
		{"Unexpected token: } in JSON", "Unexpected token: } in JSON"},
		{"token: expired at 10:00", "token: expired at 10:00"},
		{"Authorization: user bob lacks role admin", "Authorization: user bob lacks role admin"},
		{"pass=10 fail=2", "pass=10 fail=2"},
		{"requirepass \"\"", "requirepass \"\""},
		{"- name: DB_HOST\n  value: db", "- name: DB_HOST\n  value: db"},
		{strings.Repeat("ab12", 16) + "\n" + strings.Repeat("cd34", 16), strings.Repeat("ab12", 16) + "\n" + strings.Repeat("cd34", 16)},
		{"cache_key: a, monkey=b, bypass: on", "cache_key: a, monkey=b, bypass: on"},
		{"http://localhost:8080/a@b", "http://localhost:8080/a@b"},
		{"Key ID: SHA256:abc", "Key ID: SHA256:abc"},
	} {
		if got := MaskSecrets(tc.in); got != tc.want {
			t.Errorf("MaskSecrets(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func TestMaskPrivateKeys(t *testing.T) {
	line := strings.Repeat("Ab1/", 16)
	body := line + "\n" + line + "\nQUJD=="
	key := "-----BEGIN EC PRIVATE KEY-----\n" + body + "\n-----END EC PRIVATE KEY-----"
	numbered := "1:" + strings.ReplaceAll(key, "\n", "\n2:")
	escaped := strings.ReplaceAll(key, "\n", `\n`)
	for name, text := range map[string]string{
		"file": key, "numbered": numbered, "JSON": escaped, "without end": key[:len(key)-40],
		"body only": body, "indented": "  " + strings.ReplaceAll(key, "\n", "\n  "),
	} {
		got := MaskSecrets("before.\n" + text + "\n[after]")
		if strings.Contains(got, "Ab1/") || !strings.HasPrefix(got, "before.\n") || !strings.HasSuffix(got, "[after]") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestMaskSecretsHandlesLargeOutput(t *testing.T) {
	for _, unit := range []string{"a", "key", "token=", "password: x\n", "http://a:", `"`} {
		started := time.Now()
		MaskSecrets(strings.Repeat(unit, maxToolResult/len(unit)))
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Errorf("unit %q took %s", unit, elapsed)
		}
	}
}

func TestToolResultsAndErrorsMaskSecrets(t *testing.T) {
	path := fileFixture(t, "app.env", "DB_PASSWORD=hunter2\nPORT=80\n")
	registry := Registry(&remote.Runner{})
	for name, raw := range map[string]string{
		"read_file":    `{"path":"` + path + `"}`,
		"run_pipeline": `{"source":{"tool":"read_file","args":{"path":"` + path + `"}}}`,
	} {
		out, err := registry[name](context.Background(), json.RawMessage(raw))
		if err != nil || strings.Contains(out, "hunter2") || !strings.Contains(out, "DB_PASSWORD=[redacted]\nPORT=80") {
			t.Errorf("%s = %q, %v", name, out, err)
		}
	}
	_, err := registry["read_file"](context.Background(), json.RawMessage(`{"path":"/missing/password=hunter2"}`))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error = %v", err)
	}
}

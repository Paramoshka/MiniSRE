package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hosts.yaml")
	content := "known_hosts: known_hosts\nhosts:\n  web:\n    address: localhost\n    user: sre\n    key_file: id_ed25519\n  db:\n    address: 127.0.0.1\n    port: 2222\n    user: sre\n    password: secret\n    jump_host: web\ntelegram:\n  allowed_user_ids: [123]\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hosts["web"].Port != 22 || cfg.Hosts["db"].Port != 2222 || cfg.Hosts["db"].Password != "secret" {
		t.Fatal("host defaults or credentials were not loaded")
	}
	if cfg.Hosts["db"].JumpHost != "web" {
		t.Fatal("jump_host was not loaded")
	}
	if cfg.KnownHosts != filepath.Join(dir, "known_hosts") || cfg.Hosts["web"].KeyFile != filepath.Join(dir, "id_ed25519") {
		t.Fatal("relative paths were not resolved against config directory")
	}
	if _, err := Load(""); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing config accepted")
	}
}

func TestLoadRejectsInvalidConfigWithoutSecrets(t *testing.T) {
	valid := "hosts:\n  web:\n    address: localhost\n    user: sre\n    password: secret\n"
	tests := []string{
		"password: secret", "hosts: secret", "hosts: [secret", "---\n{}\n---\n{}",
		strings.Replace(valid, "web:", "local:", 1),
		strings.Replace(valid, "password: secret", "key_file: key\n    password: secret", 1),
		strings.Replace(valid, "password: secret", "port: 65536", 1),
		valid + "telegram:\n  allowed_user_ids: [-1]\n",
		valid + "lab_hosts: [missing]\n",
		valid + "lab_hosts: [web, web]\n",
		strings.Replace(valid, "password: secret", "password: secret\n    jump_host: local", 1),
		strings.Replace(valid, "password: secret", "password: secret\n    jump_host: web", 1),
		strings.Replace(valid, "password: secret", "password: secret\n    jump_host: missing", 1),
		strings.Replace(valid, "password: secret", "password: secret\n    jump_host: ' web'", 1),
		"hosts:\n  a:\n    address: localhost\n    user: sre\n    password: secret\n    jump_host: b\n  b:\n    address: localhost\n    user: sre\n    password: secret\n    jump_host: a\n",
	}
	for _, content := range tests {
		path := filepath.Join(t.TempDir(), "hosts.yaml")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil {
			t.Fatalf("invalid config accepted: %q", content)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("config error leaked secret: %v", err)
		}
	}
}

func TestResponseLanguageConfig(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, want string
		invalid          bool
	}{
		{"default", "hosts: {}\n", "ru", false},
		{"Russian", "language: ru\n", "ru", false},
		{"English", "language: en\n", "en", false},
		{"unsupported", "language: secret\n", "", true},
		{"empty", "language: ''\n", "", true},
		{"wrong type", "language: [secret]\n", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hosts.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if (err != nil) != tc.invalid || cfg.Language != tc.want {
				t.Fatalf("language=%q err=%v", cfg.Language, err)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatal("invalid language leaked its value")
			}
		})
	}
	cfg, err := Load("")
	if err != nil || cfg.Language != "ru" {
		t.Fatalf("default without config: %+v, %v", cfg, err)
	}
}

func TestMCPConfig(t *testing.T) {
	const valid = "mcp:\n  listen_address: 127.0.0.1:8787\n  allowed_hosts: [local]\n  basic_auth:\n    username: agent\n    password: secret\n"
	const files = "  tls:\n    cert_file: tls/cert.pem\n    key_file: /etc/key.pem\n"
	load := func(content string) (Config, string, error) {
		dir := t.TempDir()
		path := filepath.Join(dir, "hosts.yaml")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		return cfg, dir, err
	}
	if cfg, _, err := load(valid); err != nil || cfg.MCP.TLS.CertFile != "" {
		t.Fatalf("plain HTTP config: %+v, %v", cfg.MCP, err)
	}
	cfg, dir, err := load(valid + files)
	if err != nil || cfg.MCP.TLS.CertFile != filepath.Join(dir, "tls/cert.pem") || cfg.MCP.TLS.KeyFile != "/etc/key.pem" {
		t.Fatalf("TLS config: %+v, %v", cfg.MCP, err)
	}
	for _, content := range []string{
		strings.Replace(valid, "127.0.0.1:8787", "127.0.0.1", 1),
		strings.Replace(valid, "8787", "70000", 1),
		strings.Replace(valid, "[local]", "[]", 1),
		strings.Replace(valid, "[local]", "", 1),
		strings.Replace(valid, "[local]", "[missing]", 1),
		strings.Replace(valid, "[local]", "[local, local]", 1),
		"mcp:\n  allowed_hosts: []\n",
		strings.Replace(valid, "    password: secret\n", "", 1),
		strings.Replace(valid, "username: agent", "username: 'a:b'", 1),
		valid + "  tls:\n    cert_file: cert.pem\n",
		valid + "  tls:\n    client_ca_file: ca.pem\n",
	} {
		if _, _, err := load(content); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("invalid config %q: %v", content, err)
		}
	}
}

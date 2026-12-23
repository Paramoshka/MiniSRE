package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type Host struct {
	Address  string `yaml:"address"`
	Port     int    `yaml:"port"`
	User     string `yaml:"user"`
	KeyFile  string `yaml:"key_file"`
	Password string `yaml:"password"`
	JumpHost string `yaml:"jump_host"`
}

// MCP configures the HTTP endpoint for other agents. Without TLS files it serves plain HTTP.
type MCP struct {
	ListenAddress string   `yaml:"listen_address"`
	AllowedHosts  []string `yaml:"allowed_hosts"`
	BasicAuth     struct {
		Username string `yaml:"username"`
		Password string `yaml:"password"`
	} `yaml:"basic_auth"`
	TLS struct {
		CertFile     string `yaml:"cert_file"`
		KeyFile      string `yaml:"key_file"`
		ClientCAFile string `yaml:"client_ca_file"`
	} `yaml:"tls"`
}

type Config struct {
	Language   string          `yaml:"language"`
	KnownHosts string          `yaml:"known_hosts"`
	Hosts      map[string]Host `yaml:"hosts"`
	LabHosts   []string        `yaml:"lab_hosts"`
	Telegram   struct {
		AllowedUserIDs []int64 `yaml:"allowed_user_ids"`
	} `yaml:"telegram"`

	MCP MCP `yaml:"mcp"`
}

func Load(path string) (Config, error) {
	cfg := Config{Language: "ru"}
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, fmt.Errorf("config: open file: %w", err)
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		// YAML errors can include the value of a password, so do not echo them.
		return Config{}, errors.New("config: invalid YAML; check syntax, field names and value types")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Config{}, errors.New("config: expected one YAML document")
	}
	if cfg.Language != "ru" && cfg.Language != "en" {
		return Config{}, errors.New("config: language must be ru or en")
	}
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Config{}, fmt.Errorf("config: resolve directory: %w", err)
	}
	if cfg.KnownHosts == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Config{}, fmt.Errorf("config: find home directory: %w", err)
		}
		cfg.KnownHosts = filepath.Join(home, ".ssh", "known_hosts")
	} else {
		cfg.KnownHosts = resolvePath(base, cfg.KnownHosts)
	}
	for id, host := range cfg.Hosts {
		if id == "" || id == "local" || strings.TrimSpace(id) != id {
			return Config{}, errors.New("config: host IDs must be nonempty, trimmed and different from local")
		}
		if strings.TrimSpace(host.Address) == "" || strings.TrimSpace(host.User) == "" {
			return Config{}, fmt.Errorf("config: host %q requires address and user", id)
		}
		if (host.KeyFile == "") == (host.Password == "") {
			return Config{}, fmt.Errorf("config: host %q requires exactly one of key_file or password", id)
		}
		if host.Port == 0 {
			host.Port = 22
		}
		if host.Port < 1 || host.Port > 65535 {
			return Config{}, fmt.Errorf("config: host %q has invalid port", id)
		}
		if host.KeyFile != "" {
			host.KeyFile = resolvePath(base, host.KeyFile)
		}
		if host.JumpHost != "" {
			if strings.TrimSpace(host.JumpHost) != host.JumpHost || host.JumpHost == id || host.JumpHost == "local" {
				return Config{}, fmt.Errorf("config: host %q has invalid jump_host", id)
			}
			jump, ok := cfg.Hosts[host.JumpHost]
			if !ok {
				return Config{}, fmt.Errorf("config: host %q refers to unknown jump_host", id)
			}
			if jump.JumpHost != "" {
				return Config{}, fmt.Errorf("config: host %q jump_host must not use jump_host", id)
			}
		}
		cfg.Hosts[id] = host
	}
	for _, id := range cfg.Telegram.AllowedUserIDs {
		if id <= 0 {
			return Config{}, errors.New("config: Telegram user IDs must be positive")
		}
	}
	seenLabHosts := make(map[string]bool)
	for _, id := range cfg.LabHosts {
		if _, exists := cfg.Hosts[id]; (id != "local" && !exists) || seenLabHosts[id] {
			return Config{}, errors.New("config: lab_hosts must contain distinct configured host IDs or local")
		}
		seenLabHosts[id] = true
	}
	if !reflect.ValueOf(cfg.MCP).IsZero() {
		if err := cfg.MCP.validate(cfg.Hosts); err != nil {
			return Config{}, err
		}
		for _, path := range []*string{&cfg.MCP.TLS.CertFile, &cfg.MCP.TLS.KeyFile, &cfg.MCP.TLS.ClientCAFile} {
			if *path != "" {
				*path = resolvePath(base, *path)
			}
		}
	}
	return cfg, nil
}

func (m MCP) validate(hosts map[string]Host) error {
	_, port, err := net.SplitHostPort(m.ListenAddress)
	number, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || number < 1 || number > 65535 {
		return errors.New("config: mcp.listen_address must be host:port, such as 127.0.0.1:8787")
	}
	if m.BasicAuth.Username == "" || m.BasicAuth.Password == "" || strings.Contains(m.BasicAuth.Username, ":") {
		return errors.New("config: mcp.basic_auth requires username (without a colon) and password")
	}
	if len(m.AllowedHosts) == 0 {
		return errors.New("config: mcp.allowed_hosts must list at least one host ID or local")
	}
	seen := make(map[string]bool)
	for _, id := range m.AllowedHosts {
		if _, exists := hosts[id]; (id != "local" && !exists) || seen[id] {
			return errors.New("config: mcp.allowed_hosts must contain distinct configured host IDs or local")
		}
		seen[id] = true
	}
	if (m.TLS.CertFile == "") != (m.TLS.KeyFile == "") {
		return errors.New("config: mcp.tls requires both cert_file and key_file")
	}
	if m.TLS.ClientCAFile != "" && m.TLS.CertFile == "" {
		return errors.New("config: mcp.tls.client_ca_file requires cert_file and key_file")
	}
	return nil
}

func resolvePath(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

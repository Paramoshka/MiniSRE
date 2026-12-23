// Package mcp lets another agent question MiniSRE through one MCP tool over HTTP.
package mcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"mini-sre/internal/config"
	"mini-sre/internal/session"
)

const (
	endpoint       = "/mcp"
	maxRequestBody = 256 * 1024
	latestProtocol = "2025-11-25"

	codeParse          = -32700
	codeInvalidRequest = -32600
	codeUnknownMethod  = -32601
	codeInvalidParams  = -32602
)

// Later protocol revisions drop the initialize handshake. Their clients fall
// back to it when a request is rejected without a JSON-RPC body.
var protocols = []string{latestProtocol, "2025-06-18"}

type Server struct {
	config    func() config.Config
	version   string
	log       *log.Logger
	dialogs   *dialogs
	failures  loginFailures
	timeout   time.Duration
	keepalive time.Duration
}

func New(current func() config.Config, newSession func() *session.Session, version string, errOut io.Writer) *Server {
	return &Server{
		config: current, version: version, log: log.New(errOut, "mcp: ", 0),
		dialogs: newDialogs(newSession), timeout: 5 * time.Minute, keepalive: 10 * time.Second,
	}
}

// Run serves until ctx is canceled. The address and TLS files are read once;
// credentials follow configuration reloads.
func (s *Server) Run(ctx context.Context) error {
	cfg := s.config().MCP
	if cfg.ListenAddress == "" {
		return errors.New("mcp: the mcp section with listen_address is required in the config")
	}
	tlsConfig, err := loadTLS(cfg)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.ListenAddress)
	if err != nil {
		return fmt.Errorf("mcp: %w", err)
	}
	scheme := "https"
	if tlsConfig == nil {
		scheme = "http"
		if addr, ok := listener.Addr().(*net.TCPAddr); ok && !addr.IP.IsLoopback() {
			s.log.Print("warning: plain HTTP on a non-loopback address exposes credentials and answers to the network")
		}
	} else {
		listener = tls.NewListener(listener, tlsConfig)
	}
	server := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          s.log,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	s.log.Printf("listening on %s://%s%s", scheme, listener.Addr(), endpoint)

	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		// Active requests already see the canceled base context.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if server.Shutdown(shutdownCtx) != nil {
			server.Close()
		}
	})
	err = server.Serve(listener)
	if !stop() {
		<-stopped
		return nil
	}
	return fmt.Errorf("mcp: %w", err)
}

func loadTLS(cfg config.MCP) (*tls.Config, error) {
	if cfg.TLS.CertFile == "" {
		return nil, nil
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("mcp: load TLS certificate: %w", err)
	}
	result := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	if cfg.TLS.ClientCAFile != "" {
		data, err := os.ReadFile(cfg.TLS.ClientCAFile)
		if err != nil {
			return nil, fmt.Errorf("mcp: read client CA: %w", err)
		}
		result.ClientCAs = x509.NewCertPool()
		if !result.ClientCAs.AppendCertsFromPEM(data) {
			return nil, errors.New("mcp: client_ca_file contains no PEM certificates")
		}
		result.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return result, nil
}

type rpcRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		s.logLoginFailure(r, time.Now())
		w.Header().Set("WWW-Authenticate", `Basic realm="mini-sre", charset="UTF-8"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin requests are forbidden", http.StatusForbidden)
		return
	}
	if r.URL.Path != endpoint {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if version := r.Header.Get("MCP-Protocol-Version"); version != "" && !slices.Contains(protocols, version) {
		http.Error(w, "unsupported protocol version; start with initialize", http.StatusBadRequest)
		return
	}

	// Bound only the body: a server-wide read timeout would cancel long answers.
	control := http.NewResponseController(w)
	_ = control.SetReadDeadline(time.Now().Add(10 * time.Second))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if err != nil {
		http.Error(w, "cannot read request body", http.StatusBadRequest)
		return
	}
	_ = control.SetReadDeadline(time.Time{})

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, failure(nil, codeParse, "expected one JSON-RPC message"))
		return
	}
	if req.Version != "2.0" || req.Method == "" || string(req.ID) == "null" {
		writeJSON(w, http.StatusBadRequest, failure(nil, codeInvalidRequest, "invalid JSON-RPC request"))
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		writeJSON(w, http.StatusOK, s.initialize(req))
	case "ping":
		writeJSON(w, http.StatusOK, success(req.ID, struct{}{}))
	case "tools/list":
		writeJSON(w, http.StatusOK, success(req.ID, map[string]any{"tools": []any{askTool}}))
	case "tools/call":
		s.call(w, r, req)
	default:
		writeJSON(w, http.StatusOK, failure(req.ID, codeUnknownMethod, "method not found"))
	}
}

func (s *Server) initialize(req rpcRequest) rpcResponse {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return failure(req.ID, codeInvalidParams, "protocolVersion is required")
	}
	if !slices.Contains(protocols, params.ProtocolVersion) {
		params.ProtocolVersion = latestProtocol
	}
	return success(req.ID, map[string]any{
		"protocolVersion": params.ProtocolVersion,
		"capabilities":    map[string]any{"tools": struct{}{}},
		"serverInfo":      map[string]string{"name": "mini-sre", "version": s.version},
	})
}

func (s *Server) authorized(r *http.Request) bool {
	want := s.config().MCP.BasicAuth
	username, password, ok := r.BasicAuth()
	// Removing the section on reload revokes access.
	if !ok || want.Username == "" || want.Password == "" {
		return false
	}
	return equal(username, want.Username)&equal(password, want.Password) == 1
}

func equal(got, want string) int {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:])
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Host != "" && parsed.Host == r.Host
}

func success(id json.RawMessage, result any) rpcResponse {
	return rpcResponse{Version: "2.0", ID: id, Result: result}
}

func failure(id json.RawMessage, code int, message string) rpcResponse {
	return rpcResponse{Version: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The client may already be gone; there is nobody left to report that to.
	_ = json.NewEncoder(w).Encode(value)
}

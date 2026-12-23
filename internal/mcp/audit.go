package mcp

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"mini-sre/internal/investigation"
	"mini-sre/internal/remote"
	"mini-sre/internal/tools"
)

const (
	maxLoggedText    = 1024
	loginLogInterval = 10 * time.Second
)

// loginFailures limits log lines, because an unauthenticated client controls their rate.
type loginFailures struct {
	mu         sync.Mutex
	loggedAt   time.Time
	suppressed int
}

func (s *Server) logLoginFailure(r *http.Request, now time.Time) {
	f := &s.failures
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.loggedAt.IsZero() && now.Sub(f.loggedAt) < loginLogInterval {
		f.suppressed++
		return
	}
	s.log.Printf("unauthorized remote=%s suppressed=%d", r.RemoteAddr, f.suppressed)
	f.loggedAt, f.suppressed = now, 0
}

func (s *Server) logQuestion(remoteAddr, dialogID, question string) {
	s.log.Printf("question remote=%s dialog=%s text=%q", remoteAddr, dialogID, s.loggable(question))
}

func (s *Server) logOutcome(dialogID string, checks []investigation.Check, duration time.Duration, err error) {
	for _, check := range checks {
		s.log.Printf("check dialog=%s tool=%q status=%s args=%q", dialogID, check.Tool, checkStatus(check), s.loggable(check.Arguments))
	}
	s.log.Printf("answer dialog=%s duration=%s checks=%d failed=%t", dialogID, duration.Round(time.Millisecond), len(checks), err != nil)
	if err != nil {
		s.log.Printf("error dialog=%s text=%q", dialogID, s.loggable(err.Error()))
	}
}

// loggable masks secrets before shortening, so that a cut cannot hide their format.
func (s *Server) loggable(text string) string {
	runner := remote.Runner{Config: s.config()}
	text = tools.MaskSecrets(runner.Redact(text))
	if len(text) > maxLoggedText {
		text = strings.ToValidUTF8(text[:maxLoggedText], "") + "[truncated]"
	}
	return text
}

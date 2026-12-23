package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mini-sre/internal/agent"
	"mini-sre/internal/investigation"
	"mini-sre/internal/remote"
	"mini-sre/internal/tools"
)

const (
	maxPartialCheck = 4 * 1024
	maxPartialTotal = 32 * 1024
)

const agentPrompt = " The requester is another software agent, for example one investigating a code repository; it cannot see these hosts. " +
	"Answer with concrete evidence: host, service, observed values and relevant log lines. " +
	"Only hosts returned by list_hosts are accessible. local may be missing from that list; then always pass host_id. " +
	"If the host, service or question is ambiguous, reply with one short clarifying question; the requester can answer in the same dialog. " +
	"This channel is read-only: creating or removing labs, measuring throughput and saving files are unavailable."

var askTool = map[string]any{
	"name":  "ask_sre",
	"title": "Ask MiniSRE",
	"description": "Ask the SRE agent that has read-only access to live servers to check something: services, containers, logs, load, memory, disks, network, DNS, HTTP or TLS. " +
		"Describe the symptom, the host if known, and what you want verified. It runs its own diagnostics and returns findings with the checks performed; this can take several minutes. " +
		"It may answer with a clarifying question. To reply or follow up, pass the returned dialog ID. It cannot change anything or see your repository.",
	"inputSchema": json.RawMessage(`{"type":"object","properties":{"question":{"type":"string","minLength":1,"description":"What to check, with relevant context."},"dialog":{"type":"string","description":"Dialog ID from a previous answer; omit to start a new dialog."}},"required":["question"],"additionalProperties":false}`),
	"annotations": map[string]bool{"readOnlyHint": true, "openWorldHint": true},
}

type toolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func textResult(text string, isError bool) toolResult {
	return toolResult{Content: []textContent{{Type: "text", Text: text}}, IsError: isError}
}

func (s *Server) call(w http.ResponseWriter, r *http.Request, req rpcRequest) {
	var params struct {
		Name      string `json:"name"`
		Arguments struct {
			Question string `json:"question"`
			Dialog   string `json:"dialog"`
		} `json:"arguments"`
		Meta struct {
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSON(w, http.StatusOK, failure(req.ID, codeInvalidParams, "invalid tool call parameters"))
		return
	}
	if params.Name != askTool["name"] {
		writeJSON(w, http.StatusOK, failure(req.ID, codeInvalidParams, "unknown tool"))
		return
	}
	if strings.TrimSpace(params.Arguments.Question) == "" {
		writeJSON(w, http.StatusOK, success(req.ID, textResult("question must not be empty", true)))
		return
	}
	dialog, err := s.dialogs.acquire(params.Arguments.Dialog)
	if err != nil {
		writeJSON(w, http.StatusOK, success(req.ID, textResult(err.Error(), true)))
		return
	}

	// Answers take minutes, so stream at once: clients time out on silent responses.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	control := http.NewResponseController(w)
	_ = control.Flush()

	started := make(chan string, 32)
	done := make(chan toolResult, 1)
	go func() {
		// A disconnected client cancels the work: streams cannot be resumed.
		result := s.ask(r.Context(), dialog, params.Arguments.Question, func(tool string) {
			select {
			case started <- tool:
			default:
			}
		})
		s.dialogs.release(dialog)
		done <- result
	}()

	ticker := time.NewTicker(s.keepalive)
	defer ticker.Stop()
	progress := 0
	notify := func(message string) {
		if token := string(params.Meta.ProgressToken); token == "" || token == "null" {
			fmt.Fprint(w, ": working\n\n")
		} else {
			progress++
			writeEvent(w, map[string]any{
				"jsonrpc": "2.0", "method": "notifications/progress",
				"params": map[string]any{"progressToken": params.Meta.ProgressToken, "progress": progress, "message": message},
			})
		}
		_ = control.Flush()
	}
	for {
		select {
		case tool := <-started:
			notify("running " + tool)
		case <-ticker.C:
			notify("investigating")
		case result := <-done:
			writeEvent(w, success(req.ID, result))
			_ = control.Flush()
			return
		}
	}
}

func writeEvent(w http.ResponseWriter, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	// A failed write means the client left; its context stops the investigation.
	fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
}

func (s *Server) ask(ctx context.Context, dialog *dialog, question string, onCheck func(string)) toolResult {
	begin := time.Now()
	dialog.session.Language = s.config().Language
	result, err := investigation.Run(ctx, dialog.session, investigation.Request{
		Question: question, Timeout: s.timeout, OnCheck: onCheck,
		Deny: func(call agent.ToolCall) error {
			if tools.CreatesFiles(call.Name, json.RawMessage(call.Arguments)) {
				return errors.New("mcp: saving files is forbidden; request inline output")
			}
			return nil
		},
	})
	s.log.Printf("question answered duration=%s checks=%d failed=%t", time.Since(begin).Round(time.Millisecond), len(result.Checks), err != nil)
	if err != nil {
		s.log.Print(remote.RedactRuntimeSecrets(err.Error()))
		return textResult(partialAnswer(dialog.id, err, result.Checks), true)
	}
	return textResult(answer(dialog.id, result), false)
}

func answer(id string, result investigation.Result) string {
	var out strings.Builder
	text := strings.TrimSpace(result.Answer)
	if text == "" {
		text = "The model returned an empty answer. Ask a more specific question."
	}
	fmt.Fprintf(&out, "dialog: %s\n\n%s\n\n", id, text)
	if len(result.Checks) == 0 {
		out.WriteString("Checks performed for this question: none.\n")
		return out.String()
	}
	out.WriteString("Checks performed for this question:\n")
	for _, check := range result.Checks {
		out.WriteString(checkLine(check))
	}
	return out.String()
}

func checkLine(check investigation.Check) string {
	status := "ok"
	if check.Denied {
		status = "denied"
	} else if check.Err != nil {
		status = "failed"
	}
	return fmt.Sprintf("- %s %s: %s\n", check.Tool, check.Arguments, status)
}

// partialAnswer returns raw observations, because the failed turn is not kept in the dialog.
func partialAnswer(id string, err error, checks []investigation.Check) string {
	reason := "The investigation failed; details are in the MiniSRE log."
	switch {
	case errors.Is(err, agent.ErrContextLengthExceeded):
		reason = "The dialog exceeds the model's context limit. Omit dialog to start a new one."
	case errors.Is(err, context.DeadlineExceeded):
		reason = "The investigation ran out of time. Ask a narrower question."
	}
	var out strings.Builder
	fmt.Fprintf(&out, "dialog: %s\n\n%s This question was not saved in the dialog.\n", id, reason)
	if len(checks) == 0 {
		return out.String()
	}
	out.WriteString("\nObservations collected before the failure, without analysis:\n")
	for _, check := range checks {
		if out.Len() >= maxPartialTotal {
			out.WriteString("[remaining observations omitted]\n")
			break
		}
		out.WriteString(checkLine(check))
		text := check.Output
		if check.Err != nil {
			text = check.Err.Error()
		}
		if len(text) > maxPartialCheck {
			text = strings.ToValidUTF8(text[:maxPartialCheck], "") + "\n[truncated]"
		}
		if text != "" {
			out.WriteString(text + "\n")
		}
	}
	return out.String()
}

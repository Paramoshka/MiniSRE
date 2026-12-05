package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type processDetails struct {
	host        string
	pid         int
	status      map[string]string
	user        string
	elapsedSec  *uint64
	pcpu        string
	pmem        string
	cgroups     []string
	limits      []string
	oomScore    string
	oomScoreAdj string
	wchan       string
	limitations []string
}

func inspectProcessDefinition() Definition {
	return Definition{
		Name:        "inspect_process",
		Description: "Inspect one process by numeric PID using safe /proc/<pid> metadata and ps: executable name (15-char comm), state (including D/Z), parent PID, user/UID/GID, threads, cgroup (owning systemd unit or container), memory/swap breakdown, FD table slot size, resource limits (open files, processes, memory), OOM score, kernel wait channel (wchan) and context switches. Intentionally omits command-line arguments, environment variables, process memory and open-file paths. Defaults: host_id=local; pid is required. Read-only.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string","description":"Host ID from list_hosts; default local."},"pid":{"type":"integer","minimum":1,"maximum":2147483647,"description":"Positive numeric process ID to inspect."}},"required":["pid"],"additionalProperties":false}`),
		Run: standard(func(ctx context.Context, t *Tools, args toolArgs) (string, error) {
			return t.InspectProcess(ctx, args)
		}),
	}
}

func (t *Tools) InspectProcess(ctx context.Context, args toolArgs) (string, error) {
	if args.PID == nil || *args.PID < 1 || *args.PID > math.MaxInt32 {
		return "", errors.New("tools: pid must be a positive 32-bit integer")
	}
	pid := *args.PID
	pidStr := strconv.Itoa(pid)
	procDir := "/proc/" + pidStr

	host := args.HostID
	if host == "" {
		host = "local"
	}

	statusRes, err := t.command(ctx, args.HostID, "cat", procDir+"/status")
	if err != nil {
		return "", err
	}
	if statusRes.Truncated {
		return "", errors.New("tools: /proc/<pid>/status output was truncated")
	}
	status, err := parseProcStatus(statusRes.Stdout)
	if err != nil {
		return "", err
	}

	details := processDetails{
		host:   host,
		pid:    pid,
		status: status,
	}

	psRes, psErr := t.Runner.Run(ctx, args.HostID, "ps", "-p", pidStr, "-o", "user=,etimes=,pcpu=,pmem=")
	if psErr == nil && !psRes.Truncated {
		fields := strings.Fields(psRes.Stdout)
		if len(fields) >= 4 {
			details.user = sanitizeName(fields[0])
			if sec, parseErr := strconv.ParseUint(fields[1], 10, 64); parseErr == nil {
				details.elapsedSec = &sec
			}
			details.pcpu = sanitizeName(fields[2])
			details.pmem = sanitizeName(fields[3])
		}
	} else if psErr != nil || psRes.Truncated {
		details.limitations = append(details.limitations, "ps metadata unavailable: "+optionalError(psRes, psErr))
	}

	metaFiles := []string{
		procDir + "/cgroup",
		procDir + "/limits",
		procDir + "/oom_score",
		procDir + "/oom_score_adj",
		procDir + "/wchan",
	}
	grepArgs := append([]string{"-H", ""}, metaFiles...)
	metaRes, metaErr := t.Runner.Run(ctx, args.HostID, "grep", grepArgs...)
	if metaRes.Truncated {
		details.limitations = append(details.limitations, "supplementary /proc metadata truncated")
	} else {
		parseProcSupplementary(procDir, metaRes.Stdout, &details)
		if metaErr != nil && strings.TrimSpace(metaRes.Stderr) != "" {
			details.limitations = append(details.limitations, sanitizeName(strings.Join(splitNonemptyLines(metaRes.Stderr), "; ")))
		} else if metaErr != nil && len(details.cgroups) == 0 && len(details.limits) == 0 && details.oomScore == "" {
			details.limitations = append(details.limitations, "supplementary /proc metadata unavailable: "+optionalError(metaRes, metaErr))
		}
	}

	return formatProcessDetails(details), nil
}

func parseProcStatus(raw string) (map[string]string, error) {
	status := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		status[strings.TrimSpace(key)] = strings.TrimSpace(val)
	}
	if status["Name"] == "" || status["State"] == "" {
		return nil, errors.New("tools: invalid /proc/<pid>/status content")
	}
	return status, nil
}

func parseProcSupplementary(procDir, raw string, details *processDetails) {
	wantedLimits := []string{
		"Max open files",
		"Max processes",
		"Max locked memory",
		"Max address space",
	}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			continue
		}
		path, content, ok := strings.Cut(line, ":")
		if !ok || !strings.HasPrefix(path, procDir+"/") {
			continue
		}
		file := strings.TrimPrefix(path, procDir+"/")
		switch file {
		case "cgroup":
			trimmed := strings.TrimSpace(content)
			if trimmed != "" {
				details.cgroups = append(details.cgroups, sanitizeName(trimmed))
			}
		case "limits":
			for _, prefix := range wantedLimits {
				if strings.HasPrefix(content, prefix) {
					details.limits = append(details.limits, sanitizeName(strings.Join(strings.Fields(content), " ")))
					break
				}
			}
		case "oom_score":
			if val := strings.TrimSpace(content); val != "" {
				details.oomScore = sanitizeName(val)
			}
		case "oom_score_adj":
			if val := strings.TrimSpace(content); val != "" {
				details.oomScoreAdj = sanitizeName(val)
			}
		case "wchan":
			if val := strings.TrimSpace(content); val != "" {
				details.wchan = sanitizeName(val)
			}
		}
	}
}

func formatProcKBValue(raw string) (string, bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", false
	}
	kb, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return "", false
	}
	return humanBytes(kb * 1024), true
}

func formatFirstSecondID(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) >= 2 && fields[0] != fields[1] {
		return fmt.Sprintf("%s (effective=%s)", sanitizeName(fields[0]), sanitizeName(fields[1]))
	}
	if len(fields) >= 1 {
		return sanitizeName(fields[0])
	}
	return "unknown"
}

func formatProcessDetails(d processDetails) string {
	s := d.status
	var out strings.Builder
	fmt.Fprintf(&out, "Process %d on %s:\n", d.pid, d.host)
	fmt.Fprintf(&out, "Name: %s; State: %s", sanitizeName(s["Name"]), sanitizeName(s["State"]))
	if s["Kthread"] == "1" {
		out.WriteString(" [kernel thread]")
	}
	out.WriteString("\n")

	fmt.Fprintf(&out, "PPid: %s", sanitizeName(nonEmptyOr(s["PPid"], "unknown")))
	if s["Tgid"] != "" && s["Tgid"] != strconv.Itoa(d.pid) {
		fmt.Fprintf(&out, "; Tgid: %s", sanitizeName(s["Tgid"]))
	}
	if s["Threads"] != "" {
		fmt.Fprintf(&out, "; Threads: %s", sanitizeName(s["Threads"]))
	}
	if s["TracerPid"] != "" && s["TracerPid"] != "0" {
		fmt.Fprintf(&out, "; TracerPid: %s", sanitizeName(s["TracerPid"]))
	}
	out.WriteString("\n")

	userPart := "UID=" + formatFirstSecondID(s["Uid"]) + " GID=" + formatFirstSecondID(s["Gid"])
	if d.user != "" {
		userPart = d.user + " (" + userPart + ")"
	}
	fmt.Fprintf(&out, "Identity: %s\n", userPart)

	if d.elapsedSec != nil || d.pcpu != "" || d.pmem != "" {
		var runtimeParts []string
		if d.elapsedSec != nil {
			runtimeParts = append(runtimeParts, fmt.Sprintf("elapsed=%s (%ds)", formatDurationSeconds(*d.elapsedSec), *d.elapsedSec))
		}
		if d.pcpu != "" {
			runtimeParts = append(runtimeParts, "lifetime_cpu="+d.pcpu+"%")
		}
		if d.pmem != "" {
			runtimeParts = append(runtimeParts, "mem="+d.pmem+"%")
		}
		fmt.Fprintf(&out, "Runtime (ps): %s\n", strings.Join(runtimeParts, " "))
	}

	var memParts []string
	for _, item := range []struct{ key, label string }{
		{"VmRSS", "RSS"},
		{"VmHWM", "PeakRSS"},
		{"RssAnon", "Anon"},
		{"RssFile", "File"},
		{"RssShmem", "Shmem"},
		{"VmSwap", "Swap"},
		{"VmSize", "Virt"},
	} {
		if formatted, ok := formatProcKBValue(s[item.key]); ok {
			memParts = append(memParts, item.label+"="+formatted)
		}
	}
	if len(memParts) > 0 {
		fmt.Fprintf(&out, "Memory: %s\n", strings.Join(memParts, " "))
	}

	var schedParts []string
	if s["FDSize"] != "" {
		schedParts = append(schedParts, "fd_table_slots="+sanitizeName(s["FDSize"]))
	}
	if d.wchan != "" {
		schedParts = append(schedParts, "wchan="+d.wchan)
	}
	if d.oomScore != "" {
		oom := "oom_score=" + d.oomScore
		if d.oomScoreAdj != "" {
			oom += " (adj=" + d.oomScoreAdj + ")"
		}
		schedParts = append(schedParts, oom)
	}
	if s["voluntary_ctxt_switches"] != "" || s["nonvoluntary_ctxt_switches"] != "" {
		schedParts = append(schedParts, fmt.Sprintf("ctxt_switches=%s/%s (voluntary/nonvoluntary)",
			sanitizeName(nonEmptyOr(s["voluntary_ctxt_switches"], "?")),
			sanitizeName(nonEmptyOr(s["nonvoluntary_ctxt_switches"], "?"))))
	}
	if len(schedParts) > 0 {
		fmt.Fprintf(&out, "Kernel/FD/OOM: %s\n", strings.Join(schedParts, "; "))
	}

	if len(d.cgroups) > 0 {
		fmt.Fprintf(&out, "Cgroup:\n  %s\n", strings.Join(d.cgroups, "\n  "))
	} else {
		out.WriteString("Cgroup: unavailable\n")
	}

	if len(d.limits) > 0 {
		fmt.Fprintf(&out, "Selected limits:\n  %s\n", strings.Join(d.limits, "\n  "))
	}

	if len(d.limitations) > 0 {
		fmt.Fprintf(&out, "Limitations: %s\n", strings.Join(d.limitations, "; "))
	}
	out.WriteString("Notes: Command-line arguments, environment variables and open-file paths are omitted by design. fd_table_slots is allocated descriptor table capacity, not the current open FD count; wchan=0 means running or restricted by kernel settings.")
	return out.String()
}

func nonEmptyOr(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

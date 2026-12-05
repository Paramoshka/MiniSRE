package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	uptimePath       = "/proc/uptime"
	procStatPath     = "/proc/stat"
	osReleasePath    = "/etc/os-release"
	usrOSReleasePath = "/usr/lib/os-release"
)

type hostInfoSample struct {
	host        string
	uptimeSec   float64
	bootUnix    int64
	hasBootTime bool
	onlineCPUs  int
	allowedCPUs int
	kernel      string
	osName      string
	hostUTC     string
	timezone    string
	ntpEnabled  string
	ntpSynced   string
	localRTC    string
	limitations []string
}

func hostInfoDefinition() Definition {
	return Definition{
		Name:        "get_host_info",
		Description: "Report host baseline facts: online logical CPU count, uptime and boot time from /proc, OS release, kernel/architecture, current host UTC clock, and systemd timedatectl timezone/NTP synchronization state. Compare load average against logical CPU count; inside cgroup-limited containers, CPU quotas may still restrict capacity below online CPUs. Unavailable optional commands (such as timedatectl or os-release) are reported as check limitations rather than proof of clock drift or misconfiguration. Defaults: host_id=local. Read-only.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string","description":"Host ID from list_hosts; default local."}},"additionalProperties":false}`),
		Run: standard(func(ctx context.Context, t *Tools, args toolArgs) (string, error) {
			return t.HostInfo(ctx, args.HostID)
		}),
	}
}

func (t *Tools) HostInfo(ctx context.Context, hostID string) (string, error) {
	host := hostID
	if host == "" {
		host = "local"
	}

	uptimeRes, err := t.command(ctx, hostID, "cat", uptimePath)
	if err != nil {
		return "", err
	}
	if uptimeRes.Truncated {
		return "", errors.New("tools: /proc/uptime output was truncated")
	}
	uptimeSec, err := parseUptime(uptimeRes.Stdout)
	if err != nil {
		return "", err
	}

	statRes, err := t.command(ctx, hostID, "grep", "-E", "^(cpu[0-9]+|btime)[[:space:]]", procStatPath)
	if err != nil {
		return "", err
	}
	if statRes.Truncated {
		return "", errors.New("tools: /proc/stat CPU summary was truncated")
	}
	onlineCPUs, bootUnix, hasBoot, err := parseProcStatSummary(statRes.Stdout)
	if err != nil {
		return "", err
	}

	sample := hostInfoSample{
		host:        host,
		uptimeSec:   uptimeSec,
		bootUnix:    bootUnix,
		hasBootTime: hasBoot,
		onlineCPUs:  onlineCPUs,
	}

	if nprocRes, nprocErr := t.Runner.Run(ctx, hostID, "nproc"); nprocErr == nil && !nprocRes.Truncated {
		if n, parseErr := strconv.Atoi(strings.TrimSpace(nprocRes.Stdout)); parseErr == nil && n > 0 {
			sample.allowedCPUs = n
		} else {
			sample.limitations = append(sample.limitations, "nproc returned invalid CPU count")
		}
	} else {
		sample.limitations = append(sample.limitations, "nproc unavailable: "+optionalError(nprocRes, nprocErr))
	}

	if unameRes, unameErr := t.Runner.Run(ctx, hostID, "uname", "-srm"); unameErr == nil && !unameRes.Truncated {
		sample.kernel = sanitizeName(strings.TrimSpace(unameRes.Stdout))
	} else {
		sample.limitations = append(sample.limitations, "uname unavailable: "+optionalError(unameRes, unameErr))
	}

	osRes, osErr := t.Runner.Run(ctx, hostID, "cat", osReleasePath)
	if osErr != nil || osRes.Truncated {
		altRes, altErr := t.Runner.Run(ctx, hostID, "cat", usrOSReleasePath)
		if altErr == nil && !altRes.Truncated {
			osRes, osErr = altRes, nil
		}
	}
	if osErr == nil && !osRes.Truncated {
		sample.osName = parseOSRelease(osRes.Stdout)
	} else {
		sample.limitations = append(sample.limitations, "os-release unavailable: "+optionalError(osRes, osErr))
	}

	if dateRes, dateErr := t.Runner.Run(ctx, hostID, "date", "-u", "+%Y-%m-%dT%H:%M:%SZ"); dateErr == nil && !dateRes.Truncated {
		sample.hostUTC = sanitizeName(strings.TrimSpace(dateRes.Stdout))
	} else {
		sample.limitations = append(sample.limitations, "host UTC clock (date) unavailable: "+optionalError(dateRes, dateErr))
	}

	if tdRes, tdErr := t.Runner.Run(ctx, hostID, "timedatectl", "show"); tdErr == nil && !tdRes.Truncated {
		props := parseKeyValueLines(tdRes.Stdout)
		sample.timezone = sanitizeName(props["Timezone"])
		sample.ntpEnabled = sanitizeName(props["NTP"])
		sample.ntpSynced = sanitizeName(props["NTPSynchronized"])
		sample.localRTC = sanitizeName(props["LocalRTC"])
	} else {
		sample.limitations = append(sample.limitations, "timedatectl unavailable: "+optionalError(tdRes, tdErr))
	}

	return formatHostInfoReport(sample), nil
}

func parseUptime(raw string) (float64, error) {
	fields := strings.Fields(raw)
	if len(fields) < 1 {
		return 0, errors.New("tools: /proc/uptime returned no fields")
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 {
		return 0, errors.New("tools: invalid /proc/uptime value")
	}
	return sec, nil
}

func parseProcStatSummary(raw string) (onlineCPUs int, bootUnix int64, hasBoot bool, err error) {
	seenCPU := make(map[string]bool)
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := fields[0]
		if key == "btime" {
			val, parseErr := strconv.ParseInt(fields[1], 10, 64)
			if parseErr == nil && val > 0 {
				bootUnix = val
				hasBoot = true
			}
			continue
		}
		if strings.HasPrefix(key, "cpu") && len(key) > 3 {
			digitsOnly := true
			for i := 3; i < len(key); i++ {
				if key[i] < '0' || key[i] > '9' {
					digitsOnly = false
					break
				}
			}
			if digitsOnly {
				seenCPU[key] = true
			}
		}
	}
	if len(seenCPU) == 0 {
		return 0, 0, false, errors.New("tools: /proc/stat contained no online CPU entries")
	}
	return len(seenCPU), bootUnix, hasBoot, nil
}

func parseOSRelease(raw string) string {
	values := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = unquoteOSRelease(strings.TrimSpace(val))
	}
	if pretty := values["PRETTY_NAME"]; pretty != "" {
		return sanitizeName(pretty)
	}
	name := values["NAME"]
	ver := values["VERSION_ID"]
	if name != "" && ver != "" {
		return sanitizeName(name + " " + ver)
	}
	return sanitizeName(name)
}

func unquoteOSRelease(val string) string {
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = val[1 : len(val)-1]
	}
	replacer := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`, "\\`", "`")
	return replacer.Replace(val)
}

func parseKeyValueLines(raw string) map[string]string {
	props := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		props[key] = val
	}
	return props
}

func formatDurationSeconds(total uint64) string {
	days := total / 86400
	rem := total % 86400
	hours := rem / 3600
	rem %= 3600
	minutes := rem / 60
	seconds := rem % 60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 || days > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 || hours > 0 || days > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	parts = append(parts, fmt.Sprintf("%ds", seconds))
	return strings.Join(parts, " ")
}

func formatHostInfoReport(sample hostInfoSample) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Host info on %s:\n", sample.host)
	if sample.osName != "" {
		fmt.Fprintf(&out, "OS: %s\n", sample.osName)
	} else {
		out.WriteString("OS: unavailable\n")
	}
	if sample.kernel != "" {
		fmt.Fprintf(&out, "Kernel: %s\n", sample.kernel)
	} else {
		out.WriteString("Kernel: unavailable\n")
	}

	if sample.allowedCPUs > 0 && sample.allowedCPUs != sample.onlineCPUs {
		fmt.Fprintf(&out, "Logical CPUs: %d online (%d allowed by affinity/nproc)\n", sample.onlineCPUs, sample.allowedCPUs)
	} else {
		fmt.Fprintf(&out, "Logical CPUs: %d online\n", sample.onlineCPUs)
	}

	uptimeWhole := uint64(sample.uptimeSec)
	fmt.Fprintf(&out, "Uptime: %s (%.0fs)", formatDurationSeconds(uptimeWhole), sample.uptimeSec)
	if sample.hasBootTime {
		fmt.Fprintf(&out, "; boot_time=%s", time.Unix(sample.bootUnix, 0).UTC().Format(time.RFC3339))
	}
	out.WriteString("\n")

	if sample.hostUTC != "" {
		fmt.Fprintf(&out, "Host UTC clock: %s\n", sample.hostUTC)
	} else {
		out.WriteString("Host UTC clock: unavailable\n")
	}

	if sample.ntpSynced != "" || sample.ntpEnabled != "" || sample.timezone != "" {
		tz := sample.timezone
		if tz == "" {
			tz = "unknown"
		}
		ntp := sample.ntpEnabled
		if ntp == "" {
			ntp = "unknown"
		}
		synced := sample.ntpSynced
		if synced == "" {
			synced = "unknown"
		}
		fmt.Fprintf(&out, "Time sync (timedatectl): timezone=%s ntp_enabled=%s ntp_synchronized=%s", tz, ntp, synced)
		if sample.localRTC == "yes" {
			out.WriteString(" local_rtc=yes")
		}
		out.WriteString("\n")
	} else {
		out.WriteString("Time sync (timedatectl): unavailable\n")
	}

	if len(sample.limitations) > 0 {
		fmt.Fprintf(&out, "Limitations: %s\n", strings.Join(sample.limitations, "; "))
	}
	out.WriteString("Notes: Compare load average against logical CPU count; cgroup CPU quotas inside containers are not reflected in online host CPUs. Unavailable timedatectl is a check limitation, not proof of clock drift.")
	return out.String()
}

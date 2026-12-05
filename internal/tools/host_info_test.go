package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mini-sre/internal/remote"
)

func writeFakeTool(t *testing.T, dir, name, stdout, stderr string, exit int) {
	t.Helper()
	outFile := filepath.Join(dir, name+".stdout")
	errFile := filepath.Join(dir, name+".stderr")
	if err := os.WriteFile(outFile, []byte(stdout), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(errFile, []byte(stderr), 0600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nwhile IFS= read -r line || [ -n \"$line\" ]; do printf '%%s\\n' \"$line\"; done < %q\nwhile IFS= read -r line || [ -n \"$line\" ]; do printf '%%s\\n' \"$line\" >&2; done < %q\nexit %d\n", outFile, errFile, exit)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestParseAndFormatHostInfo(t *testing.T) {
	uptimeSec, err := parseUptime("90061.42 700000.00\n")
	if err != nil || uptimeSec != 90061.42 {
		t.Fatalf("parseUptime = %v, %v", uptimeSec, err)
	}
	cpus, bootUnix, hasBoot, err := parseProcStatSummary("cpu0 1 2 3 4\ncpu1 5 6 7 8\ncpu2 9 10 11 12\ncpu3 13 14 15 16\nbtime 1700000000\n")
	if err != nil || cpus != 4 || !hasBoot || bootUnix != 1700000000 {
		t.Fatalf("parseProcStatSummary = cpus=%d boot=%d hasBoot=%t err=%v", cpus, bootUnix, hasBoot, err)
	}
	osName := parseOSRelease("NAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n")
	if osName != "Debian GNU/Linux 13 (trixie)" {
		t.Fatalf("parseOSRelease = %q", osName)
	}

	report := formatHostInfoReport(hostInfoSample{
		host:        "web-1",
		uptimeSec:   uptimeSec,
		bootUnix:    bootUnix,
		hasBootTime: hasBoot,
		onlineCPUs:  cpus,
		allowedCPUs: 2,
		kernel:      "Linux 6.12.5-amd64 x86_64",
		osName:      osName,
		hostUTC:     "2023-11-15T23:14:21Z",
		timezone:    "UTC",
		ntpEnabled:  "yes",
		ntpSynced:   "yes",
	})
	for _, want := range []string{
		"Host info on web-1:",
		"OS: Debian GNU/Linux 13 (trixie)",
		"Kernel: Linux 6.12.5-amd64 x86_64",
		"Logical CPUs: 4 online (2 allowed by affinity/nproc)",
		"Uptime: 1d 1h 1m 1s (90061s); boot_time=2023-11-14T22:13:20Z",
		"Host UTC clock: 2023-11-15T23:14:21Z",
		"Time sync (timedatectl): timezone=UTC ntp_enabled=yes ntp_synchronized=yes",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q:\n%s", want, report)
		}
	}
}

func TestHostInfoUnavailableOptionalCommandsAreLimitations(t *testing.T) {
	if _, err := os.Stat(uptimePath); err != nil {
		t.Skipf("%s unavailable: %v", uptimePath, err)
	}
	dir := t.TempDir()
	writeFakeTool(t, dir, "timedatectl", "", "Failed to connect to bus", 1)
	writeFakeTool(t, dir, "nproc", "", "nproc: command not found", 127)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	out, err := (&Tools{Runner: &remote.Runner{}}).HostInfo(context.Background(), "local")
	if err != nil {
		t.Fatalf("HostInfo failed when optional commands were unavailable: %v", err)
	}
	for _, want := range []string{
		"Time sync (timedatectl): unavailable",
		"Limitations:",
		"nproc unavailable: nproc: command not found",
		"timedatectl unavailable: Failed to connect to bus",
		"Logical CPUs:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("HostInfo output missing %q:\n%s", want, out)
		}
	}
}

func TestHostInfoRejectsTruncatedProcSources(t *testing.T) {
	tools := &Tools{Runner: &remote.Runner{}}

	t.Run("uptime truncated", func(t *testing.T) {
		fakeCommand(t, "cat", strings.Repeat("100.0 200.0\n", 6000), "", "0")
		if _, err := tools.HostInfo(context.Background(), "local"); err == nil || !strings.Contains(err.Error(), "/proc/uptime output was truncated") {
			t.Fatalf("expected /proc/uptime truncation error, got %v", err)
		}
	})

	t.Run("proc stat truncated", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeTool(t, dir, "cat", "100.0 200.0", "", 0)
		t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
		fakeCommand(t, "grep", strings.Repeat("cpu0 1 2 3 4\n", 6000), "", "0")
		if _, err := tools.HostInfo(context.Background(), "local"); err == nil || !strings.Contains(err.Error(), "/proc/stat CPU summary was truncated") {
			t.Fatalf("expected /proc/stat truncation error, got %v", err)
		}
	})
}

func TestParseHostInfoRejectsInvalidData(t *testing.T) {
	for _, raw := range []string{"", "nan 0\n", "-1 0\n"} {
		if _, err := parseUptime(raw); err == nil {
			t.Errorf("parseUptime(%q) accepted invalid input", raw)
		}
	}
	for _, raw := range []string{"", "cpu 1 2 3\nbtime 1700000000\n", "btime 1700000000\n"} {
		if _, _, _, err := parseProcStatSummary(raw); err == nil {
			t.Errorf("parseProcStatSummary(%q) accepted missing CPU entries", raw)
		}
	}
}

func TestHostInfoRegistryValidation(t *testing.T) {
	call := Registry(&remote.Runner{})["get_host_info"]
	if call == nil {
		t.Fatal("get_host_info missing from registry")
	}
	for _, bad := range []string{`{"path":"/"}`, `{"limit":5}`, `[]`, `{bad`} {
		if _, err := call(context.Background(), json.RawMessage(bad)); err == nil {
			t.Fatalf("invalid arguments accepted: %s", bad)
		}
	}
}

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

const procStatusFixture = `Name:	nginx
Umask:	0022
State:	S (sleeping)
Tgid:	1234
Pid:	1234
PPid:	1
TracerPid:	0
Uid:	33	33	33	33
Gid:	33	33	33	33
FDSize:	256
Kthread:	0
VmPeak:	   65536 kB
VmSize:	   65536 kB
VmHWM:	   32768 kB
VmRSS:	   16384 kB
RssAnon:	    8192 kB
RssFile:	    8192 kB
RssShmem:	       0 kB
VmSwap:	    1024 kB
Threads:	4
voluntary_ctxt_switches:	150
nonvoluntary_ctxt_switches:	12
`

const procSupplementaryFixture = `/proc/1234/cgroup:0::/system.slice/nginx.service
/proc/1234/limits:Limit                     Soft Limit           Hard Limit           Units
/proc/1234/limits:Max open files            65536                65536                files
/proc/1234/limits:Max processes             4096                 4096                 processes
/proc/1234/oom_score:42
/proc/1234/oom_score_adj:0
/proc/1234/wchan:ep_poll
`

func TestParseAndFormatProcessDetails(t *testing.T) {
	status, err := parseProcStatus(procStatusFixture)
	if err != nil {
		t.Fatalf("parseProcStatus: %v", err)
	}
	elapsed := uint64(3661)
	details := processDetails{
		host:       "web-1",
		pid:        1234,
		status:     status,
		user:       "www-data",
		elapsedSec: &elapsed,
		pcpu:       "1.5",
		pmem:       "0.8",
	}
	parseProcSupplementary("/proc/1234", procSupplementaryFixture, &details)
	out := formatProcessDetails(details)
	for _, want := range []string{
		"Process 1234 on web-1:",
		"Name: nginx; State: S (sleeping)",
		"PPid: 1; Threads: 4",
		"Identity: www-data (UID=33 GID=33)",
		"Runtime (ps): elapsed=1h 1m 1s (3661s) lifetime_cpu=1.5% mem=0.8%",
		"Memory: RSS=16.0 MiB PeakRSS=32.0 MiB Anon=8.0 MiB File=8.0 MiB Shmem=0 B Swap=1.0 MiB Virt=64.0 MiB",
		"fd_table_slots=256; wchan=ep_poll; oom_score=42 (adj=0); ctxt_switches=150/12",
		"0::/system.slice/nginx.service",
		"Max open files 65536 65536 files",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

func TestInspectProcessLiveSelfAndNeverReadsSensitiveFiles(t *testing.T) {
	pid := os.Getpid()
	if _, err := os.Stat(fmt.Sprintf("/proc/%d/status", pid)); err != nil {
		t.Skipf("/proc/%d/status unavailable: %v", pid, err)
	}

	call := Registry(&remote.Runner{})["inspect_process"]
	if call == nil {
		t.Fatal("inspect_process missing from registry")
	}

	out, err := call(context.Background(), json.RawMessage(fmt.Sprintf(`{"pid":%d}`, pid)))
	if err != nil {
		t.Fatalf("inspect_process(self): %v", err)
	}
	if !strings.Contains(out, fmt.Sprintf("Process %d on local:", pid)) || !strings.Contains(out, "State:") {
		t.Fatalf("unexpected self process report:\n%s", out)
	}

	dir := t.TempDir()
	logFile := filepath.Join(dir, "invocations")
	for _, cmd := range []string{"cat", "grep", "ps"} {
		var body string
		switch cmd {
		case "cat":
			body = "#!/bin/sh\nprintf 'cat %s\\n' \"$*\" >> \"$MINISRE_LOG\"\nprintf '%s' \"$MINISRE_STATUS\"\n"
		case "grep":
			body = "#!/bin/sh\nprintf 'grep %s\\n' \"$*\" >> \"$MINISRE_LOG\"\nprintf '%s' \"$MINISRE_SUPP\"\n"
		case "ps":
			body = "#!/bin/sh\nprintf 'ps %s\\n' \"$*\" >> \"$MINISRE_LOG\"\nprintf 'www-data 120 0.5 1.2\\n'\n"
		}
		if err := os.WriteFile(filepath.Join(dir, cmd), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("MINISRE_LOG", logFile)
	t.Setenv("MINISRE_STATUS", procStatusFixture)
	t.Setenv("MINISRE_SUPP", procSupplementaryFixture)

	if _, err := call(context.Background(), json.RawMessage(`{"pid":1234}`)); err != nil {
		t.Fatalf("mocked inspect_process: %v", err)
	}
	invocations, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"cmdline", "environ", "/mem", "/fd", "/fdinfo"} {
		if strings.Contains(string(invocations), forbidden) {
			t.Fatalf("inspect_process accessed forbidden path %q: %s", forbidden, invocations)
		}
	}
}

func TestInspectProcessValidationAndMissingPID(t *testing.T) {
	argsFile := fakeCommand(t, "cat", "", "cat: /proc/999999/status: No such file or directory\n", "1")
	call := Registry(&remote.Runner{})["inspect_process"]

	for _, bad := range []string{
		`{}`, `{"pid":0}`, `{"pid":-5}`, `{"pid":"123"}`, `{"pid":1.5}`,
		`{"pid":1,"path":"/"}`, `null`, `{bad`,
	} {
		if _, err := call(context.Background(), json.RawMessage(bad)); err == nil {
			t.Fatalf("invalid arguments accepted: %s", bad)
		}
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("cat ran before pid validation")
	}

	if _, err := call(context.Background(), json.RawMessage(`{"pid":999999}`)); err == nil {
		t.Fatal("missing PID should return an error")
	}
}

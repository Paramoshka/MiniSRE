package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"mini-sre/internal/remote"
)

const containerRows = "abc123\tweb-1\tnginx:latest\trunning\tUp 2 hours (healthy)\t0.0.0.0:80->80/tcp\n" +
	"def456\tdb-1\tpostgres:16\texited\tExited (1) 3 hours ago\t5432/tcp\n"

const containerStatsRows = "abc123\tweb-1\t12.50%\t256MiB / 512MiB\t50.00%\t1.2MB / 3.4MB\t8.0MB / 0B\t14\n" +
	"def456\tworker-1\t105.20%\t510MiB / 512MiB\t99.61%\t500kB / 100kB\t0B / 12MB\t42\n"

func TestListContainers(t *testing.T) {
	call := Registry(&remote.Runner{})["list_containers"]
	for _, tc := range []struct {
		name, raw, wantArgs, want string
	}{
		{
			name:     "all containers",
			raw:      `{}`,
			wantArgs: "ps\n--all\n--last\n100\n--format\n" + containerFormat + "\n",
			want:     "Docker containers on local (all containers):",
		},
		{
			name:     "running only",
			raw:      `{"running_only":true}`,
			wantArgs: "ps\n--last\n100\n--filter\nstatus=running\n--format\n" + containerFormat + "\n",
			want:     "Docker containers on local (running containers):",
		},
		{
			name:     "limit",
			raw:      `{"limit":1}`,
			wantArgs: "ps\n--all\n--last\n1\n--format\n" + containerFormat + "\n",
			want:     "additional containers may be omitted",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argsFile := fakeCommand(t, "docker", containerRows, "", "0")
			out, err := call(context.Background(), json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("list_containers: %v", err)
			}
			if !strings.Contains(out, tc.want) || !strings.Contains(out, "web-1") {
				t.Fatalf("output = %q, want %q", out, tc.want)
			}
			if tc.name == "limit" && strings.Contains(out, "db-1") {
				t.Fatalf("row limit not applied: %q", out)
			}
			args, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatal(err)
			}
			if string(args) != tc.wantArgs {
				t.Fatalf("docker arguments = %q, want %q", args, tc.wantArgs)
			}
		})
	}
}

func TestListContainersEmptyAndErrors(t *testing.T) {
	call := Registry(&remote.Runner{})["list_containers"]
	fakeCommand(t, "docker", "", "", "0")
	out, err := call(context.Background(), json.RawMessage(`{}`))
	if err != nil || out != "No containers found." {
		t.Fatalf("empty list = %q, %v", out, err)
	}
	out, err = call(context.Background(), json.RawMessage(`{"running_only":true}`))
	if err != nil || out != "No running containers found." {
		t.Fatalf("empty running list = %q, %v", out, err)
	}

	fakeCommand(t, "docker", "", "permission denied while connecting to the daemon\n", "1")
	if _, err := call(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("Docker failure was hidden")
	}

	fakeCommand(t, "docker", strings.Repeat("x", 70000), "", "0")
	if _, err := call(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("truncated Docker output was accepted")
	}
}

func TestListContainersRejectsArgumentsBeforeExecution(t *testing.T) {
	argsFile := fakeCommand(t, "docker", "", "", "0")
	call := Registry(&remote.Runner{})["list_containers"]
	for _, raw := range []string{
		`{"limit":0}`, `{"limit":501}`, `{"limit":1.5}`, `{"limit":"1"}`,
		`{"running":true}`, `null`, `[]`, `{bad`,
	} {
		if _, err := call(context.Background(), json.RawMessage(raw)); err == nil {
			t.Fatalf("invalid arguments accepted: %s", raw)
		}
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("docker ran before argument validation")
	}
}

func TestContainerStats(t *testing.T) {
	call := Registry(&remote.Runner{})["get_container_stats"]
	if call == nil {
		t.Fatal("get_container_stats missing from registry")
	}

	argsFile := fakeCommand(t, "docker", containerStatsRows, "", "0")
	out, err := call(context.Background(), json.RawMessage(`{"limit":1}`))
	if err != nil {
		t.Fatalf("get_container_stats: %v", err)
	}
	if !strings.Contains(out, "Docker container resource usage on local") || !strings.Contains(out, "web-1") || strings.Contains(out, "worker-1") || !strings.Contains(out, "additional running containers may be omitted") {
		t.Fatalf("unexpected container stats output:\n%s", out)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := "stats\n--no-stream\n--format\n" + containerStatsFormat + "\n"
	if string(args) != wantArgs {
		t.Fatalf("docker stats arguments = %q, want %q", args, wantArgs)
	}

	argsFile = fakeCommand(t, "docker", containerStatsRows, "", "0")
	if _, err := call(context.Background(), json.RawMessage(`{"container":"web-1"}`)); err != nil {
		t.Fatalf("get_container_stats(container): %v", err)
	}
	args, err = os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(args), "--\nweb-1\n") {
		t.Fatalf("docker stats container argument = %q", args)
	}

	fakeCommand(t, "docker", "", "", "0")
	out, err = call(context.Background(), json.RawMessage(`{}`))
	if err != nil || out != "No running containers found." {
		t.Fatalf("empty container stats = %q, %v", out, err)
	}

	argsFile = fakeCommand(t, "docker", "", "", "0")
	for _, raw := range []string{
		`{"limit":0}`, `{"limit":501}`, `{"container":"-a"}`, `{"container":"web*"}`,
		`{"container":"a; id"}`, `{"service":"web"}`, `null`, `{bad`,
	} {
		if _, err := call(context.Background(), json.RawMessage(raw)); err == nil {
			t.Fatalf("invalid arguments accepted: %s", raw)
		}
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("docker ran before argument validation")
	}

	fakeCommand(t, "docker", strings.Repeat("x", 70000), "", "0")
	if _, err := call(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("truncated docker stats output accepted")
	}
}

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"mini-sre/internal/remote"
)

const (
	containerFormat      = "{{.ID}}\t{{.Names}}\t{{.Image}}\t{{.State}}\t{{.Status}}\t{{.Ports}}"
	containerStatsFormat = "{{.ID}}\t{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}\t{{.NetIO}}\t{{.BlockIO}}\t{{.PIDs}}"
)

func containerStatsDefinition() Definition {
	return Definition{
		Name:        "get_container_stats",
		Description: "Read a one-shot resource usage snapshot for running Docker containers via docker stats --no-stream: ID, name, CPU%, memory usage vs limit, memory %, cumulative network/block I/O and PID count. Optional container restricts the snapshot to one container name or ID. MEM USAGE / LIMIT reflects the container cgroup limit (or host memory when unlimited); NET I/O and BLOCK I/O are cumulative since container start, not rates; CPU% can exceed 100% across multiple cores. Defaults: host_id=local, limit=100 (1..500). Requires Docker CLI and daemon access. Read-only.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string","description":"Host ID from list_hosts; default local."},"container":{"type":"string","description":"Optional single Docker container name or ID, without patterns."},"limit":{"type":"integer","minimum":1,"maximum":500,"description":"Maximum rows returned; default 100."}},"additionalProperties":false}`),
		Run: standard(func(ctx context.Context, t *Tools, args toolArgs) (string, error) {
			return t.ContainerStats(ctx, args)
		}),
		Pipeline: pipelineStage(func(_ context.Context, _ *Tools, args toolArgs) (remote.Stage, error) {
			cmd, limit, err := containerStatsCommand(args)
			if err != nil {
				return remote.Stage{}, err
			}
			return remote.Stage{Commands: []remote.Command{cmd}, HeadLines: limit}, nil
		}),
	}
}

func containersCommand(args toolArgs) (remote.Command, int, error) {
	limit := 100
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 500 {
		return remote.Command{}, 0, errors.New("tools: limit must be 1..500")
	}
	flags := []string{"ps"}
	if !args.RunningOnly {
		flags = append(flags, "--all")
	}
	// --last bounds the daemon response to the requested number of containers.
	// It has no effect on selection: docker ps already returns newest first.
	flags = append(flags, "--last", strconv.Itoa(limit))
	if args.RunningOnly {
		flags = append(flags, "--filter", "status=running")
	}
	flags = append(flags, "--format", containerFormat)
	return remote.Command{Program: "docker", Args: flags}, limit, nil
}

func containerStatsCommand(args toolArgs) (remote.Command, int, error) {
	limit := 100
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 500 {
		return remote.Command{}, 0, errors.New("tools: limit must be 1..500")
	}
	if args.Container != "" && !serviceName.MatchString(args.Container) {
		return remote.Command{}, 0, errors.New("tools: invalid container name or ID; use one container without patterns")
	}
	flags := []string{"stats", "--no-stream", "--format", containerStatsFormat}
	if args.Container != "" {
		flags = append(flags, "--", args.Container)
	}
	return remote.Command{Program: "docker", Args: flags}, limit, nil
}

func (t *Tools) Containers(ctx context.Context, args toolArgs) (string, error) {
	cmd, limit, err := containersCommand(args)
	if err != nil {
		return "", err
	}
	result, err := t.command(ctx, args.HostID, cmd.Program, cmd.Args...)
	if err != nil {
		return "", err
	}
	if result.Truncated {
		return "", fmt.Errorf("tools: docker container output was truncated before the requested %d rows; lower limit", limit)
	}
	rows := splitNonemptyLines(result.Stdout)
	scope := "all containers"
	if args.RunningOnly {
		scope = "running containers"
	}
	if len(rows) == 0 {
		if args.RunningOnly {
			return "No running containers found.", nil
		}
		return "No containers found.", nil
	}
	host := args.HostID
	if host == "" {
		host = "local"
	}
	count := min(limit, len(rows))
	var out strings.Builder
	fmt.Fprintf(&out, "Docker containers on %s (%s):\n", host, scope)
	fmt.Fprintf(&out, "ID\tNAME\tIMAGE\tSTATE\tSTATUS\tPORTS\n%s", strings.Join(rows[:count], "\n"))
	if len(rows) > limit {
		fmt.Fprintf(&out, "\n[container list limited to %d rows; additional containers may be omitted]", limit)
	}
	if result.Stderr != "" {
		fmt.Fprintf(&out, "\n%s", strings.TrimSpace(result.Stderr))
	}
	return out.String(), nil
}

func (t *Tools) ContainerStats(ctx context.Context, args toolArgs) (string, error) {
	cmd, limit, err := containerStatsCommand(args)
	if err != nil {
		return "", err
	}
	result, err := t.command(ctx, args.HostID, cmd.Program, cmd.Args...)
	if err != nil {
		return "", err
	}
	if result.Truncated {
		return "", errors.New("tools: docker stats output was truncated; specify container or lower limit")
	}
	rows := splitNonemptyLines(result.Stdout)
	if len(rows) == 0 {
		return "No running containers found.", nil
	}
	host := args.HostID
	if host == "" {
		host = "local"
	}
	count := min(limit, len(rows))
	var out strings.Builder
	fmt.Fprintf(&out, "Docker container resource usage on %s (snapshot):\n", host)
	fmt.Fprintf(&out, "ID\tNAME\tCPU%%\tMEM USAGE / LIMIT\tMEM%%\tNET I/O\tBLOCK I/O\tPIDS\n%s", strings.Join(rows[:count], "\n"))
	if len(rows) > limit {
		fmt.Fprintf(&out, "\n[container stats limited to %d rows; additional running containers may be omitted]", limit)
	}
	if result.Stderr != "" {
		fmt.Fprintf(&out, "\n%s", strings.TrimSpace(result.Stderr))
	}
	out.WriteString("\nNotes: MEM USAGE / LIMIT reflects the container cgroup limit (or host memory when unlimited); NET I/O and BLOCK I/O are cumulative since container start; CPU% can exceed 100% across multiple cores.")
	return out.String(), nil
}

func splitNonemptyLines(raw string) []string {
	var rows []string
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) != "" {
			rows = append(rows, line)
		}
	}
	return rows
}

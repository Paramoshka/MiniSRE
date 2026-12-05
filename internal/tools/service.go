package tools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"mini-sre/internal/remote"
)

const (
	systemdStatusProperties = "LoadState,UnitFileState,ActiveState,SubState,Result,ExecMainStatus,NRestarts,ActiveEnterTimestamp,InactiveEnterTimestamp,ExecMainExitTimestamp,MemoryCurrent,MemoryMax,TasksCurrent,FragmentPath,Triggers,TriggeredBy"
	dockerStatusFormat      = `{"State":{{json .State}},"RestartCount":{{json .RestartCount}},"Memory":{{json .HostConfig.Memory}},"NanoCpus":{{json .HostConfig.NanoCpus}},"PidsLimit":{{json .HostConfig.PidsLimit}},"RestartPolicy":{{json .HostConfig.RestartPolicy}}}`
)

var (
	serviceName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:@\\-]*$`)
	journalBootID = regexp.MustCompile(`^[0-9a-f]{32}$`)

	systemdUnitSuffixes = []string{
		".service",
		".socket",
		".timer",
		".mount",
		".automount",
		".target",
		".path",
		".slice",
		".scope",
		".swap",
		".device",
	}
)

type ServiceTarget struct {
	Name    string `json:"service"`
	Backend string `json:"backend"`
	Scope   string `json:"scope"`
}

func hasSystemdUnitSuffix(name string) bool {
	for _, suffix := range systemdUnitSuffixes {
		if len(name) > len(suffix) && strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func (s ServiceTarget) normalized(required bool) (ServiceTarget, error) {
	if s.Backend == "" {
		s.Backend = "systemd"
	}
	if s.Backend != "systemd" && s.Backend != "docker" {
		return ServiceTarget{}, errors.New("tools: backend must be systemd or docker")
	}
	if s.Backend == "systemd" {
		if s.Scope == "" {
			s.Scope = "system"
		}
		if s.Scope != "system" && s.Scope != "user" {
			return ServiceTarget{}, errors.New("tools: scope must be system or user")
		}
	} else if s.Scope != "" {
		return ServiceTarget{}, errors.New("tools: scope is only supported for systemd")
	}
	if s.Name == "" {
		if required || s.Backend == "docker" {
			return ServiceTarget{}, errors.New("tools: service is required")
		}
		return s, nil
	}
	if !serviceName.MatchString(s.Name) {
		return ServiceTarget{}, errors.New("tools: invalid service name; use one unit or container ID, without patterns")
	}
	if s.Backend == "systemd" && !hasSystemdUnitSuffix(s.Name) {
		s.Name += ".service"
	}
	return s, nil
}

func serviceStatusCommand(target ServiceTarget) (remote.Command, ServiceTarget, error) {
	target, err := target.normalized(true)
	if err != nil {
		return remote.Command{}, target, err
	}
	if target.Backend == "systemd" {
		flags := []string{"show", "--no-pager", "--property=" + systemdStatusProperties}
		if target.Scope == "user" {
			flags = append(flags, "--user")
		}
		flags = append(flags, "--", target.Name)
		return remote.Command{Program: "systemctl", Args: flags}, target, nil
	}
	return remote.Command{Program: "docker", Args: []string{"inspect", "--type=container", "--format=" + dockerStatusFormat, "--", target.Name}}, target, nil
}

func failedServicesCommand(args toolArgs) (remote.Command, error) {
	scope := args.Scope
	if scope == "" {
		scope = "system"
	}
	if scope != "system" && scope != "user" {
		return remote.Command{}, errors.New("tools: scope must be system or user")
	}
	flags := []string{}
	if scope == "user" {
		flags = append(flags, "--user")
	}
	flags = append(flags, "--failed", "--no-pager", "--plain", "--no-legend")
	return remote.Command{Program: "systemctl", Args: flags}, nil
}

func (t *Tools) FailedServices(ctx context.Context, hostID, scope string) (string, error) {
	cmd, err := failedServicesCommand(toolArgs{ServiceTarget: ServiceTarget{Scope: scope}})
	if err != nil {
		return "", err
	}
	result, err := t.command(ctx, hostID, cmd.Program, cmd.Args...)
	if err != nil {
		return "", err
	}
	if scope == "" {
		scope = "system"
	}
	host := hostID
	if host == "" {
		host = "local"
	}
	if strings.TrimSpace(result.Stdout) == "" {
		return fmt.Sprintf("No failed systemd units on %s in the %s scope.", host, scope), nil
	}
	return fmt.Sprintf("Failed systemd units on %s (scope=%s):\n%s", host, scope, commandOutput(result)), nil
}

func (t *Tools) ServiceStatus(ctx context.Context, hostID string, target ServiceTarget) (string, error) {
	cmd, target, err := serviceStatusCommand(target)
	if err != nil {
		return "", err
	}
	result, err := t.command(ctx, hostID, cmd.Program, cmd.Args...)
	if err == nil && target.Backend == "systemd" && strings.Contains(result.Stdout, "LoadState=not-found") {
		return "", fmt.Errorf("tools: unit %q not found in %s scope", target.Name, target.Scope)
	}
	if err != nil {
		return "", err
	}
	return commandOutput(result), nil
}

func journalOutput(output string) (string, error) {
	switch output {
	case "":
		return "short-iso", nil
	case "short-iso", "cat":
		return output, nil
	}
	return "", errors.New("tools: output must be short-iso or cat")
}

func journalPriority(priority string) (string, error) {
	if priority == "" {
		return "", nil
	}
	switch priority {
	case "emerg", "alert", "crit", "err", "warning", "notice", "info", "debug":
		return "--priority=" + priority, nil
	}
	return "", errors.New("tools: priority must be emerg, alert, crit, err, warning, notice, info or debug")
}

func journalBoot(boot string) (string, error) {
	switch boot {
	case "":
		return "", nil
	case "current":
		return "--boot=0", nil
	case "previous":
		return "--boot=-1", nil
	}
	if journalBootID.MatchString(boot) {
		return "--boot=" + boot, nil
	}
	return "", errors.New("tools: boot must be current, previous or a 32-character lowercase hexadecimal boot ID")
}

func serviceLogsCommand(args toolArgs) (remote.Command, error) {
	target, err := args.ServiceTarget.normalized(false)
	if err != nil {
		return remote.Command{}, err
	}
	lines, minutes := 100, 60
	if args.Lines != nil {
		lines = *args.Lines
	}
	if args.SinceMinutes != nil {
		minutes = *args.SinceMinutes
	}
	if lines < 1 || lines > 500 || minutes < 1 {
		return remote.Command{}, errors.New("tools: lines must be 1..500 and since_minutes must be positive")
	}
	if target.Backend == "docker" {
		if args.Priority != "" || args.Boot != "" || args.Output != "" {
			return remote.Command{}, errors.New("tools: priority, boot and output are only supported for systemd")
		}
		return remote.Command{Program: "docker", Args: []string{"logs", "--timestamps", "--tail=" + strconv.Itoa(lines), "--since=" + strconv.Itoa(minutes) + "m", "--", target.Name}}, nil
	}
	output, err := journalOutput(args.Output)
	if err != nil {
		return remote.Command{}, err
	}
	priorityFlag, err := journalPriority(args.Priority)
	if err != nil {
		return remote.Command{}, err
	}
	bootFlag, err := journalBoot(args.Boot)
	if err != nil {
		return remote.Command{}, err
	}
	flags := []string{"--no-pager", "--output=" + output, "--lines=" + strconv.Itoa(lines), "--since=-" + strconv.Itoa(minutes) + "min"}
	if priorityFlag != "" {
		flags = append(flags, priorityFlag)
	}
	if bootFlag != "" {
		flags = append(flags, bootFlag)
	}
	if target.Scope == "user" {
		flags = append(flags, "--user")
	}
	if target.Name != "" {
		if target.Scope == "user" {
			flags = append(flags, "--user-unit="+target.Name)
		} else {
			flags = append(flags, "--unit="+target.Name)
		}
	}
	return remote.Command{Program: "journalctl", Args: flags}, nil
}

func (t *Tools) ServiceLogs(ctx context.Context, args toolArgs) (string, error) {
	cmd, err := serviceLogsCommand(args)
	if err != nil {
		return "", err
	}
	result, err := t.command(ctx, args.HostID, cmd.Program, cmd.Args...)
	if err != nil {
		return "", err
	}
	out := commandOutput(result)
	if strings.TrimSpace(out) == "" {
		return "No log entries in the requested interval.", nil
	}
	return out, nil
}

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const procMountsPath = "/proc/mounts"

var virtualFSTypes = map[string]bool{
	"anon_inodefs": true,
	"autofs":       true,
	"binfmt_misc":  true,
	"bpf":          true,
	"cgroup":       true,
	"cgroup2":      true,
	"configfs":     true,
	"debugfs":      true,
	"devpts":       true,
	"devtmpfs":     true,
	"efivarfs":     true,
	"fusectl":      true,
	"hugetlbfs":    true,
	"mqueue":       true,
	"nsfs":         true,
	"pipefs":       true,
	"proc":         true,
	"pstore":       true,
	"ramfs":        true,
	"rpc_pipefs":   true,
	"securityfs":   true,
	"sockfs":       true,
	"sysfs":        true,
	"tracefs":      true,
}

type mountsArgs struct {
	HostID         string `json:"host_id"`
	ReadOnlyOnly   bool   `json:"read_only_only"`
	IncludeVirtual bool   `json:"include_virtual"`
	Limit          *int   `json:"limit"`
}

type mountEntry struct {
	source  string
	target  string
	fsType  string
	mode    string
	options string
}

func mountsDefinition() Definition {
	return Definition{
		Name:        "get_mounts",
		Description: "Inspect mounted filesystems and mount options (rw vs ro) from /proc/mounts. Useful when writes fail with Read-only file system despite free space, or to check network/container mounts. By default kernel pseudo-filesystems (proc, sysfs, cgroup2, devpts, etc.) are omitted; set include_virtual=true to include them, or read_only_only=true to list only read-only mounts. squashfs, iso9660 and some container/systemd bind mounts are read-only by design; an unexpected ro on writable storage (ext4, xfs, btrfs) may indicate a kernel error remount. Defaults: host_id=local, read_only_only=false, include_virtual=false, limit=100 (1..500). Read-only.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string","description":"Host ID from list_hosts; default local."},"read_only_only":{"type":"boolean","description":"Only return mounts with the ro option; default false."},"include_virtual":{"type":"boolean","description":"Include kernel pseudo-filesystems such as proc, sysfs and cgroup2; default false."},"limit":{"type":"integer","minimum":1,"maximum":500,"description":"Maximum rows returned; default 100."}},"additionalProperties":false}`),
		Run: func(ctx context.Context, t *Tools, raw json.RawMessage) (string, error) {
			var args mountsArgs
			if err := decodeObject(raw, &args); err != nil {
				return "", err
			}
			return t.Mounts(ctx, args)
		},
	}
}

func (t *Tools) Mounts(ctx context.Context, args mountsArgs) (string, error) {
	limit := 100
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > 500 {
		return "", errors.New("tools: limit must be 1..500")
	}
	host := args.HostID
	if host == "" {
		host = "local"
	}

	result, err := t.command(ctx, args.HostID, "cat", procMountsPath)
	if err != nil {
		return "", err
	}
	if result.Truncated {
		return "", errors.New("tools: /proc/mounts output was truncated")
	}

	entries, err := parseProcMounts(result.Stdout)
	if err != nil {
		return "", err
	}

	filtered := make([]mountEntry, 0, len(entries))
	for _, entry := range entries {
		if !args.IncludeVirtual && virtualFSTypes[entry.fsType] {
			continue
		}
		if args.ReadOnlyOnly && entry.mode != "ro" {
			continue
		}
		filtered = append(filtered, entry)
	}

	scope := "non-virtual filesystems"
	if args.IncludeVirtual {
		scope = "all filesystems"
	}
	if args.ReadOnlyOnly {
		scope = "read-only " + scope
	}

	if len(filtered) == 0 {
		return fmt.Sprintf("No matching mounts on %s (%s).", host, scope), nil
	}

	count := min(limit, len(filtered))
	var out strings.Builder
	fmt.Fprintf(&out, "Mounted filesystems on %s (%s):\n", host, scope)
	out.WriteString("MODE\tTARGET\tFSTYPE\tSOURCE\tOPTIONS\n")
	for _, entry := range filtered[:count] {
		fmt.Fprintf(&out, "%s\t%s\t%s\t%s\t%s\n",
			entry.mode,
			sanitizeMountField(entry.target),
			sanitizeMountField(entry.fsType),
			sanitizeMountField(entry.source),
			sanitizeMountField(redactMountOptions(entry.options)))
	}
	if len(filtered) > limit {
		fmt.Fprintf(&out, "[mounts limited to %d rows; %d additional matching mounts omitted]\n", limit, len(filtered)-limit)
	}
	out.WriteString("Notes: squashfs, iso9660 and some systemd/container bind mounts are read-only by design. Correlate unexpected ro on writable filesystems (ext4, xfs, btrfs) with kernel/journal errors.")
	return out.String(), nil
}

func parseProcMounts(raw string) ([]mountEntry, error) {
	lines := splitNonemptyLines(raw)
	if len(lines) == 0 {
		return nil, errors.New("tools: /proc/mounts returned no entries")
	}
	entries := make([]mountEntry, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return nil, errors.New("tools: malformed /proc/mounts entry")
		}
		options := fields[3]
		entries = append(entries, mountEntry{
			source:  unescapeProcMount(fields[0]),
			target:  unescapeProcMount(fields[1]),
			fsType:  unescapeProcMount(fields[2]),
			mode:    mountAccessMode(options),
			options: options,
		})
	}
	return entries, nil
}

func mountAccessMode(options string) string {
	mode := "-"
	for _, opt := range strings.Split(options, ",") {
		switch opt {
		case "ro":
			return "ro"
		case "rw":
			mode = "rw"
		}
	}
	return mode
}

func unescapeProcMount(field string) string {
	return strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	).Replace(field)
}

func sanitizeMountField(value string) string {
	// Replace tabs as well as control characters so tabular columns stay aligned.
	return strings.ReplaceAll(sanitizeName(value), `\x09`, `\t`)
}

func isSensitiveMountOptionKey(key string) bool {
	switch strings.ToLower(key) {
	case "password", "password2", "pass", "passwd", "passphrase",
		"secret", "secret_key", "access_key",
		"token", "auth_token", "api_key", "apikey",
		"sas", "sharedaccesssignature":
		return true
	default:
		return false
	}
}

func redactMountOptions(options string) string {
	parts := strings.Split(options, ",")
	for i, part := range parts {
		key, _, ok := strings.Cut(part, "=")
		if ok && isSensitiveMountOptionKey(key) {
			parts[i] = key + "=[redacted]"
		}
	}
	return strings.Join(parts, ",")
}

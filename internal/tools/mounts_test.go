package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"mini-sre/internal/remote"
)

const procMountsFixture = `sysfs /sys sysfs rw,nosuid,nodev,noexec,relatime 0 0
proc /proc proc rw,nosuid,nodev,noexec,relatime 0 0
/dev/sda1 / ext4 rw,relatime,errors=remount-ro 0 0
/dev/sdb1 /srv/data\040store xfs ro,relatime,attr2,inode64 0 0
//10.0.0.5/share /mnt/share cifs rw,username=backup,password=topsecret,password2=rotatedsecret,api_key=key123,vers=3.0 0 0
`

func TestMountsFiltersEscapingAndRedaction(t *testing.T) {
	call := Registry(&remote.Runner{})["get_mounts"]
	if call == nil {
		t.Fatal("get_mounts missing from registry")
	}

	fakeCommand(t, "cat", procMountsFixture, "", "0")
	out, err := call(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get_mounts: %v", err)
	}
	if strings.Contains(out, "\t/proc\t") || strings.Contains(out, "\t/sys\t") {
		t.Fatalf("virtual mounts were not excluded by default:\n%s", out)
	}
	if !strings.Contains(out, "rw\t/\text4\t/dev/sda1\t") || !strings.Contains(out, "ro\t/srv/data store\txfs\t/dev/sdb1\t") {
		t.Fatalf("expected real mounts with octal unescaping:\n%s", out)
	}
	for _, secret := range []string{"topsecret", "rotatedsecret", "key123"} {
		if strings.Contains(out, secret) {
			t.Fatalf("mount option credential %q leaked:\n%s", secret, out)
		}
	}
	for _, redacted := range []string{"password=[redacted]", "password2=[redacted]", "api_key=[redacted]"} {
		if !strings.Contains(out, redacted) {
			t.Fatalf("expected %q in output:\n%s", redacted, out)
		}
	}

	out, err = call(context.Background(), json.RawMessage(`{"read_only_only":true}`))
	if err != nil {
		t.Fatalf("get_mounts(read_only_only): %v", err)
	}
	if strings.Contains(out, "/dev/sda1") || !strings.Contains(out, "ro\t/srv/data store\txfs") {
		t.Fatalf("read_only_only filter failed:\n%s", out)
	}

	out, err = call(context.Background(), json.RawMessage(`{"include_virtual":true,"limit":2}`))
	if err != nil {
		t.Fatalf("get_mounts(include_virtual, limit): %v", err)
	}
	if !strings.Contains(out, "/sys\tsysfs") || !strings.Contains(out, "additional matching mounts omitted") {
		t.Fatalf("include_virtual or limit failed:\n%s", out)
	}
}

func TestMountsEmptyErrorsAndValidation(t *testing.T) {
	argsFile := fakeCommand(t, "cat", "/dev/sda1 / ext4 rw,relatime 0 0\n", "", "0")
	call := Registry(&remote.Runner{})["get_mounts"]

	for _, bad := range []string{`{"limit":0}`, `{"limit":501}`, `{"path":"/"}`, `null`, `{bad`} {
		if _, err := call(context.Background(), json.RawMessage(bad)); err == nil {
			t.Fatalf("invalid arguments accepted: %s", bad)
		}
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("cat ran before argument validation")
	}

	out, err := call(context.Background(), json.RawMessage(`{"read_only_only":true}`))
	if err != nil || !strings.Contains(out, "No matching mounts on local") {
		t.Fatalf("empty read_only_only = %q, %v", out, err)
	}

	fakeCommand(t, "cat", "broken-line\n", "", "0")
	if _, err := call(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("malformed /proc/mounts entry accepted")
	}

	fakeCommand(t, "cat", strings.Repeat("/dev/sda1 / ext4 rw 0 0\n", 4000), "", "0")
	if _, err := call(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("truncated /proc/mounts output accepted")
	}
}

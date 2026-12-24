package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"lan-deploy/internal/deploy"
)

func TestIsMountReadOnly(t *testing.T) {
	mounts := strings.Join([]string{
		"/dev/sda3 /tmp/lan-deploy/mnt-win fuseblk rw,relatime,user_id=0,group_id=0,allow_other,blksize=4096 0 0",
		"/dev/sdb1 /tmp/lan-deploy/mnt-ro fuseblk ro,relatime,errors=remount-ro 0 0",
		"/dev/sdc1 /tmp/lan-deploy/mnt-err-ro ext4 rw,relatime,errors=remount-ro 0 0",
	}, "\n")

	if isMountReadOnly(mounts, "/tmp/lan-deploy/mnt-win") {
		t.Fatal("expected rw mount to report read-only=false")
	}
	if !isMountReadOnly(mounts, "/tmp/lan-deploy/mnt-ro/") {
		t.Fatal("expected ro mount (with trailing slash) to report read-only=true")
	}
	if isMountReadOnly(mounts, "/tmp/lan-deploy/mnt-err-ro") {
		t.Fatal("expected errors=remount-ro with rw option to report read-only=false")
	}
	if isMountReadOnly(mounts, "/tmp/lan-deploy/not-mounted") {
		t.Fatal("expected missing mountpoint to report read-only=false")
	}
}

func TestMountNTFSWritableCleanMount(t *testing.T) {
	var cmds []string
	run := func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
		cmds = append(cmds, spec.String())
		return nil, nil
	}
	readMounts := func() string {
		return "/dev/sda3 /tmp/lan-deploy/mnt-win fuseblk rw,relatime 0 0\n"
	}

	if err := mountNTFSWritable(context.Background(), "/dev/sda3", "/tmp/lan-deploy/mnt-win", run, readMounts, nil); err != nil {
		t.Fatalf("mountNTFSWritable: %v", err)
	}
	want := []string{"ntfs-3g -o rw,remove_hiberfile /dev/sda3 /tmp/lan-deploy/mnt-win"}
	if len(cmds) != len(want) || cmds[0] != want[0] {
		t.Fatalf("commands = %v, want %v", cmds, want)
	}
}

func TestMountNTFSWritableRecoversFromReadOnlyFallback(t *testing.T) {
	var cmds []string
	mountAttempt := 0
	run := func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
		cmds = append(cmds, spec.String())
		if spec.Name == "ntfs-3g" {
			mountAttempt++
		}
		return nil, nil
	}
	readMounts := func() string {
		if mountAttempt == 1 {
			return "/dev/sda3 /tmp/lan-deploy/mnt-win fuseblk ro,relatime 0 0\n"
		}
		return "/dev/sda3 /tmp/lan-deploy/mnt-win fuseblk rw,relatime 0 0\n"
	}

	if err := mountNTFSWritable(context.Background(), "/dev/sda3", "/tmp/lan-deploy/mnt-win", run, readMounts, nil); err != nil {
		t.Fatalf("mountNTFSWritable: %v", err)
	}
	want := []string{
		"ntfs-3g -o rw,remove_hiberfile /dev/sda3 /tmp/lan-deploy/mnt-win",
		"umount /tmp/lan-deploy/mnt-win",
		"ntfsfix -d /dev/sda3",
		"ntfs-3g -o rw,remove_hiberfile /dev/sda3 /tmp/lan-deploy/mnt-win",
	}
	if len(cmds) != len(want) {
		t.Fatalf("commands = %v, want %v", cmds, want)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Fatalf("cmd[%d] = %q, want %q", i, cmds[i], want[i])
		}
	}
}

func TestMountNTFSWritableRecoversFromInitialMountFailure(t *testing.T) {
	var cmds []string
	mountAttempt := 0
	run := func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
		cmds = append(cmds, spec.String())
		if spec.Name == "ntfs-3g" {
			mountAttempt++
			if mountAttempt == 1 {
				return nil, errors.New("Windows is hibernated, refused to mount")
			}
		}
		return nil, nil
	}
	readMounts := func() string {
		return "/dev/sda3 /tmp/lan-deploy/mnt-win fuseblk rw,relatime 0 0\n"
	}

	if err := mountNTFSWritable(context.Background(), "/dev/sda3", "/tmp/lan-deploy/mnt-win", run, readMounts, nil); err != nil {
		t.Fatalf("mountNTFSWritable: %v", err)
	}
	want := []string{
		"ntfs-3g -o rw,remove_hiberfile /dev/sda3 /tmp/lan-deploy/mnt-win",
		"ntfsfix -d /dev/sda3",
		"ntfs-3g -o rw,remove_hiberfile /dev/sda3 /tmp/lan-deploy/mnt-win",
	}
	if len(cmds) != len(want) {
		t.Fatalf("commands = %v, want %v", cmds, want)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Fatalf("cmd[%d] = %q, want %q", i, cmds[i], want[i])
		}
	}
}

func TestMountNTFSWritableErrorsWhenStillReadOnlyAfterNtfsfix(t *testing.T) {
	var cmds []string
	run := func(_ context.Context, spec deploy.CommandSpec) ([]byte, error) {
		cmds = append(cmds, spec.String())
		return nil, nil
	}
	readMounts := func() string {
		return "/dev/sda3 /tmp/lan-deploy/mnt-win fuseblk ro,relatime 0 0\n"
	}

	err := mountNTFSWritable(context.Background(), "/dev/sda3", "/tmp/lan-deploy/mnt-win", run, readMounts, nil)
	if err == nil || !strings.Contains(err.Error(), "mounted read-only") {
		t.Fatalf("expected mounted read-only error, got %v", err)
	}
	if len(cmds) == 0 || cmds[len(cmds)-1] != "umount /tmp/lan-deploy/mnt-win" {
		t.Fatalf("expected final umount cleanup, got commands=%v", cmds)
	}
}

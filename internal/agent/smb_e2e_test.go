package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveMountSMBEdgeCases(t *testing.T) {
	shareURL := strings.TrimSpace(os.Getenv("LAN_DEPLOY_SMB_TEST_URL"))
	if shareURL == "" {
		t.Skip("set LAN_DEPLOY_SMB_TEST_URL to run real smbd MountSMB edge-case tests")
	}
	user := os.Getenv("LAN_DEPLOY_SMB_TEST_USER")
	pass := os.Getenv("LAN_DEPLOY_SMB_TEST_PASS")
	expectedFile := strings.TrimSpace(os.Getenv("LAN_DEPLOY_SMB_TEST_FILE"))
	expectedContent := os.Getenv("LAN_DEPLOY_SMB_TEST_CONTENT")
	deniedFile := strings.TrimSpace(os.Getenv("LAN_DEPLOY_SMB_TEST_DENIED_FILE"))

	host := &LiveHost{Logf: t.Logf}

	t.Run("wrong username rejected", func(t *testing.T) {
		mnt := filepath.Join(t.TempDir(), "mnt-bad-user")
		if unmount, err := host.MountSMB(context.Background(), shareURL, user+"-nonexistent", pass, mnt); err == nil {
			if unmount != nil {
				unmount()
			}
			t.Fatal("expected MountSMB with wrong username to fail")
		}
	})

	t.Run("non-existent share rejected", func(t *testing.T) {
		badShare := strings.TrimRight(shareURL, `/\`) + "-missing"
		mnt := filepath.Join(t.TempDir(), "mnt-bad-share")
		if unmount, err := host.MountSMB(context.Background(), badShare, user, pass, mnt); err == nil {
			if unmount != nil {
				unmount()
			}
			t.Fatalf("expected MountSMB(%q) to fail", badShare)
		}
	})

	t.Run("windows backslash URL normalizes and unmounts cleanly", func(t *testing.T) {
		winURL := strings.ReplaceAll(shareURL, "/", `\`) + `\`
		mnt := filepath.Join(t.TempDir(), "mnt-win-url")
		unmount, err := host.MountSMB(context.Background(), winURL, user, pass, mnt)
		if err != nil {
			t.Fatalf("LiveHost.MountSMB(%q) failed: %v", winURL, err)
		}
		if expectedFile != "" {
			got, err := os.ReadFile(filepath.Join(mnt, expectedFile))
			if err != nil {
				unmount()
				t.Fatalf("read %s via backslash URL mount: %v", expectedFile, err)
			}
			if expectedContent != "" && string(got) != expectedContent {
				unmount()
				t.Fatalf("content = %q, want %q", string(got), expectedContent)
			}
		}
		unmount()
		if expectedFile != "" {
			if _, err := os.Stat(filepath.Join(mnt, expectedFile)); err == nil {
				t.Fatalf("expected %s to be inaccessible after unmount()", expectedFile)
			}
		}
	})

	if deniedFile != "" {
		t.Run("unreadable chmod 0000 file on share denied", func(t *testing.T) {
			mnt := filepath.Join(t.TempDir(), "mnt-denied-file")
			unmount, err := host.MountSMB(context.Background(), shareURL, user, pass, mnt)
			if err != nil {
				t.Fatalf("LiveHost.MountSMB(%q) failed: %v", shareURL, err)
			}
			defer unmount()
			if data, err := os.ReadFile(filepath.Join(mnt, deniedFile)); err == nil {
				t.Fatalf("expected permission error reading %s on share, got %d bytes", deniedFile, len(data))
			}
		})
	}
}

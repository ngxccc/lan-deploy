package pxe

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func performTFTPRRQ(t *testing.T, serverAddr *net.UDPAddr, filename string) (data []byte, errCode uint16, errMsg string) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen UDP client: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	if _, err := conn.WriteToUDP(buildTestTFTPRRQ(filename, "octet"), serverAddr); err != nil {
		t.Fatalf("send RRQ %q: %v", filename, err)
	}

	buf := make([]byte, 2048)
	var out bytes.Buffer
	for {
		n, peer, err := conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("read TFTP response for %q: %v", filename, err)
		}
		if n < 4 {
			t.Fatalf("short TFTP packet (%d bytes) for %q", n, filename)
		}
		op := binary.BigEndian.Uint16(buf[0:2])
		switch op {
		case tftpOpERROR:
			code := binary.BigEndian.Uint16(buf[2:4])
			msg := string(bytes.TrimRight(buf[4:n], "\x00"))
			return nil, code, msg
		case tftpOpDATA:
			block := binary.BigEndian.Uint16(buf[2:4])
			out.Write(buf[4:n])
			ack := make([]byte, 4)
			binary.BigEndian.PutUint16(ack[0:2], tftpOpACK)
			binary.BigEndian.PutUint16(ack[2:4], block)
			_, _ = conn.WriteToUDP(ack, peer)
			if n-4 < tftpDefaultBlksize {
				return out.Bytes(), 0, ""
			}
		default:
			t.Fatalf("unexpected TFTP opcode %d for %q", op, filename)
		}
	}
}

func TestTFTPE2EProbesTraversalAndPermissions(t *testing.T) {
	bootDir := t.TempDir()
	wantPayload := bytes.Repeat([]byte("GRUB-OK-"), 80) // >512 bytes to exercise multi-block ACK
	if err := os.WriteFile(filepath.Join(bootDir, "valid.efi"), wantPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	lockedPath := filepath.Join(bootDir, "locked.efi")
	if err := os.WriteFile(lockedPath, []byte("SECRET"), 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(lockedPath, 0o644)

	var logMu sync.Mutex
	var logs []string
	logger := func(msg string) {
		logMu.Lock()
		logs = append(logs, msg)
		logMu.Unlock()
	}
	resetLogs := func() {
		logMu.Lock()
		logs = nil
		logMu.Unlock()
	}
	hasRejectedLog := func() (bool, []string) {
		logMu.Lock()
		defer logMu.Unlock()
		cp := append([]string(nil), logs...)
		for _, line := range cp {
			if strings.Contains(line, "rejected") {
				return true, cp
			}
		}
		return false, cp
	}

	svc := NewService(Config{
		BootAssetsDir: bootDir,
		ServerIP:      net.ParseIP("127.0.0.1"),
		HTTPPort:      8080,
	}, logger)

	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.wg.Add(1)
	go svc.serveTFTPConn(ctx, conn)
	defer conn.Close()
	serverAddr := conn.LocalAddr().(*net.UDPAddr)

	t.Run("valid multi-block transfer succeeds", func(t *testing.T) {
		resetLogs()
		got, errCode, errMsg := performTFTPRRQ(t, serverAddr, "valid.efi")
		if errCode != 0 {
			t.Fatalf("unexpected TFTP error %d: %s", errCode, errMsg)
		}
		if !bytes.Equal(got, wantPayload) {
			t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got), len(wantPayload))
		}
	})

	benignProbes := []string{
		"revocations.efi",
		"/grub/x86_64-efi/command.lst",
		"/grub/x86_64-efi/fs.lst",
		"/grub/x86_64-efi/crypto.lst",
		"/grub/x86_64-efi/terminal.lst",
	}
	for _, probe := range benignProbes {
		t.Run("benign optional probe silent "+probe, func(t *testing.T) {
			resetLogs()
			_, errCode, _ := performTFTPRRQ(t, serverAddr, probe)
			if errCode != tftpErrFileNotFound {
				t.Fatalf("probe %q error code = %d, want %d (file not found)", probe, errCode, tftpErrFileNotFound)
			}
			// Give server goroutine a moment to emit any log line.
			time.Sleep(30 * time.Millisecond)
			if rejected, all := hasRejectedLog(); rejected {
				t.Fatalf("benign probe %q should not log rejected, got: %v", probe, all)
			}
		})
	}

	noisyFailures := []string{
		"missing-boot-file.efi",
		"../secret.txt",
		`..\secret.txt`,
	}
	for _, name := range noisyFailures {
		t.Run("real missing or traversal logs rejected "+name, func(t *testing.T) {
			resetLogs()
			_, errCode, _ := performTFTPRRQ(t, serverAddr, name)
			if errCode == 0 {
				t.Fatalf("expected TFTP error for %q", name)
			}
			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if rejected, _ := hasRejectedLog(); rejected {
					return
				}
				time.Sleep(15 * time.Millisecond)
			}
			_, all := hasRejectedLog()
			t.Fatalf("expected rejected log for %q, got: %v", name, all)
		})
	}

	t.Run("unreadable file chmod 0000 returns error and logs rejected", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not enforce POSIX 0000 read permissions via os.Chmod")
		}
		if os.Geteuid() == 0 {
			t.Skip("DAC read permission is bypassed as root")
		}
		resetLogs()
		_, errCode, _ := performTFTPRRQ(t, serverAddr, "locked.efi")
		if errCode == 0 {
			t.Fatal("expected TFTP error for unreadable locked.efi")
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if rejected, _ := hasRejectedLog(); rejected {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		_, all := hasRejectedLog()
		t.Fatalf("expected rejected log for locked.efi, got: %v", all)
	})
}

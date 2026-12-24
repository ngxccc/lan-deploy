package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

const maxImagel32LibFileBytes = 32 * 1024 * 1024

var (
	builtinImagel32LoaderPath = "/lib/ld-linux.so.2"
	builtinImagel32LibDir     = "/lib/i386-linux-gnu"
)

func hasBuiltinImagel32Runtime() bool {
	if _, err := os.Stat(builtinImagel32LoaderPath); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(builtinImagel32LibDir, "libc.so.6")); err != nil {
		return false
	}
	return true
}

// prepareImagel32Runtime downloads and extracts /plugins/imagel32-libs.tar.gz into
// <workDir>/lib32 when executing the 32-bit imagel32 fallback binary on Alpine x86_64 (musl)
// initramfs, and symlinks /lib/ld-linux.so.2 -> <workDir>/lib32/ld-linux.so.2 if absent.
func (r *AgentRunner) prepareImagel32Runtime(ctx context.Context, pluginURL, binaryPath string) {
	if !strings.EqualFold(filepath.Base(binaryPath), "imagel32") {
		r.imagel32LibDir = ""
		return
	}
	if hasBuiltinImagel32Runtime() {
		r.imagel32LibDir = builtinImagel32LibDir
		r.log("[AGENT] Using built-in 32-bit glibc runtime (%s)", builtinImagel32LibDir)
		return
	}
	libsURL := deriveImagel32LibsURL(pluginURL)
	if libsURL == "" {
		libsURL = r.resolveURL(contract.TeraBytePlugin32LibsRoute)
	}
	archivePath := filepath.Join(r.workDir, "imagel32-libs.tar.gz")
	if err := r.transport.DownloadFile(ctx, libsURL, archivePath, 0o644, nil); err != nil {
		r.log("[AGENT] Note: optional 32-bit runtime libs %s unavailable (%v); using system libs", libsURL, err)
		return
	}
	lib32Dir := filepath.Join(r.workDir, "lib32")
	count, err := extractImagel32LibsTarGz(archivePath, lib32Dir)
	_ = os.Remove(archivePath)
	if err != nil || count == 0 {
		r.log("[AGENT] WARN: failed to extract imagel32 runtime libs: %v", err)
		return
	}
	r.imagel32LibDir = lib32Dir
	r.log("[AGENT] Prepared %d 32-bit runtime libs in %s", count, lib32Dir)

	// UPX-packed ELF32 binaries invoke /lib/ld-linux.so.2 directly.
	// On Alpine x86_64 (musl), /lib/ld-linux.so.2 does not exist and does not collide with ld-musl.
	ldSrc := filepath.Join(lib32Dir, "ld-linux.so.2")
	if _, err := os.Stat(ldSrc); err == nil {
		if _, err := os.Lstat("/lib/ld-linux.so.2"); os.IsNotExist(err) {
			if linkErr := os.Symlink(ldSrc, "/lib/ld-linux.so.2"); linkErr != nil {
				r.log("[AGENT] WARN: unable to symlink /lib/ld-linux.so.2 -> %s: %v", ldSrc, linkErr)
			}
		}
	}
}

func deriveImagel32LibsURL(pluginURL string) string {
	trimmed := strings.TrimSpace(pluginURL)
	if trimmed == "" {
		return ""
	}
	if strings.HasSuffix(trimmed, contract.TeraBytePlugin32Route) {
		return strings.TrimSuffix(trimmed, contract.TeraBytePlugin32Route) + contract.TeraBytePlugin32LibsRoute
	}
	return ""
}

func extractImagel32LibsTarGz(archivePath, destDir string) (int, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("open gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return 0, fmt.Errorf("mkdir %s: %w", destDir, err)
	}

	tr := tar.NewReader(gz)
	count := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return count, fmt.Errorf("read tar: %w", err)
		}
		// Only accept flat basenames (reject path traversal or subdirectories).
		clean := strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./")
		if clean == "" || strings.Contains(clean, "/") || clean == "." || clean == ".." {
			continue
		}
		targetPath := filepath.Join(destDir, clean)
		switch hdr.Typeflag {
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxImagel32LibFileBytes {
				continue
			}
			out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				return count, err
			}
			_, copyErr := io.Copy(out, io.LimitReader(tr, maxImagel32LibFileBytes))
			closeErr := out.Close()
			if copyErr != nil {
				return count, copyErr
			}
			if closeErr != nil {
				return count, closeErr
			}
			count++
		case tar.TypeSymlink:
			linkBase := path.Base(strings.ReplaceAll(hdr.Linkname, "\\", "/"))
			if linkBase == "" || linkBase == "." || linkBase == ".." || strings.Contains(linkBase, "/") {
				continue
			}
			_ = os.Remove(targetPath)
			if err := os.Symlink(linkBase, targetPath); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}

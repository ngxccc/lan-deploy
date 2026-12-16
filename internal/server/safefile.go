package server

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	errPathForbidden = errors.New("path forbidden")
	errPathNotFound  = errors.New("path not found")
)

// resolveSafeFile resolves relPath strictly inside baseDir with lexical and EvalSymlinks containment,
// matching the security guarantees of TFTP asset serving.
func resolveSafeFile(baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" ||
		strings.Contains(relPath, "\x00") ||
		strings.Contains(relPath, "\\") {
		return "", errPathForbidden
	}

	for _, seg := range strings.Split(relPath, "/") {
		if seg == ".." {
			return "", errPathForbidden
		}
	}

	cleaned := path.Clean(strings.TrimLeft(relPath, "/"))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", errPathForbidden
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", errPathNotFound
	}

	targetPath := filepath.Join(absBase, filepath.FromSlash(cleaned))
	relCheck, err := filepath.Rel(absBase, targetPath)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", errPathForbidden
	}

	resolvedBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errPathNotFound
		}
		return "", errPathForbidden
	}

	resolvedTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errPathNotFound
		}
		return "", errPathForbidden
	}

	relResolved, err := filepath.Rel(resolvedBase, resolvedTarget)
	if err != nil || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) || filepath.IsAbs(relResolved) {
		return "", errPathForbidden
	}

	info, err := os.Stat(resolvedTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errPathNotFound
		}
		return "", errPathForbidden
	}
	if !info.Mode().IsRegular() {
		return "", errPathForbidden
	}
	return resolvedTarget, nil
}

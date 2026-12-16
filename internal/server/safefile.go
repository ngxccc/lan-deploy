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

// resolveSafePath resolves relPath strictly inside baseDir with lexical and EvalSymlinks containment.
func resolveSafePath(baseDir, relPath string) (string, os.FileInfo, error) {
	if strings.TrimSpace(relPath) == "" ||
		strings.Contains(relPath, "\x00") ||
		strings.Contains(relPath, "\\") {
		return "", nil, errPathForbidden
	}

	for _, seg := range strings.Split(relPath, "/") {
		if seg == ".." {
			return "", nil, errPathForbidden
		}
	}

	cleaned := path.Clean(strings.TrimLeft(relPath, "/"))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", nil, errPathForbidden
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", nil, errPathNotFound
	}

	targetPath := filepath.Join(absBase, filepath.FromSlash(cleaned))
	relCheck, err := filepath.Rel(absBase, targetPath)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", nil, errPathForbidden
	}

	resolvedBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, errPathNotFound
		}
		return "", nil, errPathForbidden
	}

	resolvedTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, errPathNotFound
		}
		return "", nil, errPathForbidden
	}

	relResolved, err := filepath.Rel(resolvedBase, resolvedTarget)
	if err != nil || relResolved == "." || relResolved == ".." || strings.HasPrefix(relResolved, ".."+string(filepath.Separator)) || filepath.IsAbs(relResolved) {
		return "", nil, errPathForbidden
	}

	info, err := os.Stat(resolvedTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, errPathNotFound
		}
		return "", nil, errPathForbidden
	}
	return resolvedTarget, info, nil
}

// resolveSafeFile resolves relPath strictly inside baseDir and requires a regular file.
func resolveSafeFile(baseDir, relPath string) (string, error) {
	resolvedTarget, info, err := resolveSafePath(baseDir, relPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errPathForbidden
	}
	return resolvedTarget, nil
}

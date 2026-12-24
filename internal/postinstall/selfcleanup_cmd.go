package postinstall

import (
	"fmt"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

// buildDetachedSelfCleanupCmdLine constructs a detached cmd.exe command that waits
// briefly for lan-deploy-agent.exe to exit and then deletes baseDir (including the
// runner binary and log file) with retries.
func buildDetachedSelfCleanupCmdLine(baseDir string) string {
	cleanDir := filepath.Clean(strings.TrimSpace(baseDir))
	cleanDir = strings.ReplaceAll(cleanDir, `"`, "")
	if cleanDir == "" || cleanDir == `\` || cleanDir == "/" || cleanDir == "." {
		cleanDir = contract.PostInstallWindowsBaseDir
	}
	return fmt.Sprintf(
		`cmd.exe /C "ping -n 3 127.0.0.1 >nul & for /L %%i in (1,1,10) do (if exist "%s" (rmdir /s /q "%s" >nul 2>&1 & ping -n 2 127.0.0.1 >nul))"`,
		cleanDir,
		cleanDir,
	)
}

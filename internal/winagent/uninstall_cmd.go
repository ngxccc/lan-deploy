package winagent

import (
	"fmt"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

// buildDetachedUninstallCmdLine builds a raw Windows cmd.exe command line that works
// reliably inside Session 0 Windows Services (no console stdin for timeout.exe),
// avoids Go's argv quote-escaping issues, and retries rmdir until the agent exits.
func buildDetachedUninstallCmdLine(configDir string) string {
	cleanDir := filepath.Clean(strings.TrimSpace(configDir))
	cleanDir = strings.ReplaceAll(cleanDir, `"`, "")
	if cleanDir == "" || cleanDir == `\` || cleanDir == "/" || cleanDir == "." {
		cleanDir = contract.PostInstallWindowsBaseDir
	}
	return fmt.Sprintf(
		`cmd.exe /C "ping -n 3 127.0.0.1 >nul & sc.exe stop %s >nul 2>&1 & sc.exe delete %s >nul 2>&1 & for /L %%i in (1,1,10) do (if exist "%s" (rmdir /s /q "%s" >nul 2>&1 & ping -n 2 127.0.0.1 >nul))"`,
		contract.WinAgentServiceName,
		contract.WinAgentServiceName,
		cleanDir,
		cleanDir,
	)
}

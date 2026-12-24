package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

func (r *AgentRunner) applyPostInstall(ctx context.Context, winMount string, req deploy.PostInstallStageRequest) (bool, error) {
	if !req.Config.Enabled || !req.Config.HasItems() {
		return false, nil
	}
	if err := deploy.ValidatePostInstallConfig(req.Config); err != nil {
		return false, err
	}

	programDataDir, _, err := deploy.ResolvePathCaseInsensitive(winMount, "ProgramData")
	if err != nil {
		return false, fmt.Errorf("resolve ProgramData for post-install staging: %w", err)
	}
	stageDir := filepath.Join(programDataDir, deploy.PostInstallDirName)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return false, fmt.Errorf("create post-install stage dir: %w", err)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(req.ServerURL), "/")

	if req.RunnerBinaryPath == "" {
		tmpExePath := filepath.Join(stageDir, ".lan-deploy-agent.exe.tmp")
		defer func() { _ = os.Remove(tmpExePath) }()

		meta, metaErr := r.fetchWindowsRunnerMeta(ctx, baseURL)
		downloadPath := contract.RouteWinRunnerBinary
		expectedSHA := ""
		needDryStub := false

		if metaErr != nil {
			var httpErr *HTTPStatusError
			if r.dryRun && errors.As(metaErr, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
				r.log("[DRY-RUN][WARN] windows runner meta missing (HTTP 404); using synthetic PE stub for staging validation")
				needDryStub = true
			} else {
				return false, fmt.Errorf("fetch windows post-install runner metadata: %w", metaErr)
			}
		} else if !meta.Available {
			if r.dryRun {
				r.log("[DRY-RUN][WARN] windows runner lan-deploy-agent.exe unavailable on server; using synthetic PE stub for staging validation")
				needDryStub = true
			} else {
				return false, fmt.Errorf("windows post-install runner lan-deploy-agent.exe is unavailable on server (place lan-deploy-agent.exe in dist/ or workspace root)")
			}
		} else {
			if strings.TrimSpace(meta.DownloadPath) != "" {
				downloadPath = meta.DownloadPath
			}
			expectedSHA = strings.ToLower(strings.TrimSpace(meta.SHA256))
		}

		if needDryStub {
			if err := writeDryRunPEStub(tmpExePath); err != nil {
				return false, fmt.Errorf("write dry-run PE stub: %w", err)
			}
			req.RunnerBinaryPath = tmpExePath
		} else {
			if !strings.HasPrefix(downloadPath, "/") {
				downloadPath = "/" + downloadPath
			}
			runnerURL := baseURL + downloadPath
			r.log("[AGENT] Downloading native Windows post-install runner %s", runnerURL)
			if err := r.transport.DownloadFile(ctx, runnerURL, tmpExePath, 0o755, nil); err != nil {
				var httpErr *HTTPStatusError
				if r.dryRun && errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
					r.log("[DRY-RUN][WARN] windows runner binary missing (HTTP 404 at %s); using synthetic PE stub", runnerURL)
					if err := writeDryRunPEStub(tmpExePath); err != nil {
						return false, fmt.Errorf("write dry-run PE stub: %w", err)
					}
					expectedSHA = ""
				} else {
					return false, fmt.Errorf("download windows post-install runner: %w", err)
				}
			} else if _, statErr := os.Stat(tmpExePath); os.IsNotExist(statErr) && r.dryRun {
				// DryRunTransport logs without writing to disk; materialize valid PE stub so staging validation executes.
				if err := writeDryRunPEStub(tmpExePath); err != nil {
					return false, fmt.Errorf("write dry-run PE stub: %w", err)
				}
				expectedSHA = ""
			}

			req.RunnerBinaryPath = tmpExePath
			req.RunnerSHA256 = expectedSHA
		}
	}

	if req.Config.NICDriverPack != "" && req.NICDriverZipPath == "" {
		tmpZipPath := filepath.Join(stageDir, ".nic-pack.zip")
		defer func() { _ = os.Remove(tmpZipPath) }()
		nicURL := baseURL + contract.RoutePostInstallPrefix + "drivers/" + url.PathEscape(req.Config.NICDriverPack)
		r.log("[AGENT] Downloading offline NIC driver pack %s onto Windows partition", nicURL)
		if err := r.transport.DownloadFile(ctx, nicURL, tmpZipPath, 0o644, nil); err != nil {
			var httpErr *HTTPStatusError
			if r.dryRun && errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
				r.log("[DRY-RUN][WARN] offline NIC driver pack missing (HTTP 404 at %s); skipping extraction", nicURL)
			} else {
				return false, fmt.Errorf("download offline NIC driver pack %s: %w", req.Config.NICDriverPack, err)
			}
		} else if _, statErr := os.Stat(tmpZipPath); statErr == nil {
			req.NICDriverZipPath = tmpZipPath
		}
	}
	if err := deploy.StagePostInstallOnWindows(ctx, r.host, winMount, req); err != nil {
		return false, err
	}
	if r.dryRun {
		r.log("[DRY-RUN] Post-Install staged and validated; completing without Windows reboot handoff")
		return false, nil
	}
	return true, nil
}

func (r *AgentRunner) runPostDeploy(
	ctx context.Context,
	clientID string,
	task *contract.DeployTask,
	plan *deploy.PartitionPlan,
	serverUnixTime int64,
	pollReceivedAt time.Time,
) (bool, error) {
	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StatePostDeploy,
		ProgressPercent: 92,
		CurrentStep:     "Installing bootloader & patching BCD",
	})

	winMount := filepath.Join(r.workDir, "mnt-win")
	espMount := filepath.Join(r.workDir, "mnt-esp")
	postInstallPending := false

	if err := func() error {
		r.log("[POST] Mounting NTFS Windows partition %s at %s", plan.WindowsPartPath, winMount)
		unmountWin, err := r.host.MountNTFS(ctx, plan.WindowsPartPath, winMount)
		if err != nil {
			return fmt.Errorf("mount Windows partition %s: %w", plan.WindowsPartPath, err)
		}
		r.log("[POST] Mounted NTFS Windows partition %s", plan.WindowsPartPath)
		if unmountWin != nil {
			defer unmountWin()
		}

		if plan.Firmware == contract.FirmwareUEFI {
			r.log("[POST] Mounting FAT ESP partition %s at %s", plan.ESPPartPath, espMount)
			unmountESP, err := r.host.MountFAT(ctx, plan.ESPPartPath, espMount)
			if err != nil {
				return fmt.Errorf("mount ESP %s: %w", plan.ESPPartPath, err)
			}
			r.log("[POST] Mounted FAT ESP partition %s", plan.ESPPartPath)
			if unmountESP != nil {
				defer unmountESP()
			}
		}

		if task.BCDTemplateURL != "" {
			templateBytes, skipped, err := r.fetchBCDTemplate(ctx, r.resolveURL(task.BCDTemplateURL))
			if err != nil {
				return fmt.Errorf("download BCD template: %w", err)
			}
			if !skipped {
				var patchedBCD []byte
				if plan.Firmware == contract.FirmwareUEFI {
					diskGUID, winPartGUID, espPartGUID := r.resolveOnDiskUEFIGUIDs(ctx, plan)
					r.log("[POST] Patching UEFI BCD (disk=%s win_p%d=%s esp_p1=%s)", diskGUID, plan.WindowsPartIndex, winPartGUID, espPartGUID)
					patchedBCD, err = deploy.PatchUEFIBCDWithESP(templateBytes, diskGUID, winPartGUID, espPartGUID)
				} else {
					r.log("[POST] Patching Legacy BCD (diskSig=0x%08X winStart=%d)", plan.DiskSignature, plan.WindowsPartStartBytes)
					patchedBCD, err = deploy.PatchLegacyBCD(templateBytes, plan.DiskSignature, plan.WindowsPartStartBytes)
				}
				if err != nil {
					return fmt.Errorf("patch BCD: %w", err)
				}
				if err := deploy.InstallBootloader(ctx, r.host, plan, winMount, espMount, patchedBCD, r.log); err != nil {
					return fmt.Errorf("install bootloader: %w", err)
				}
			}
		}

		if task.AssignedHostname != "" {
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StatePostDeploy,
				ProgressPercent: 95,
				CurrentStep:     fmt.Sprintf("Setting hostname %s", task.AssignedHostname),
			})
			systemHive, _, hiveErr := deploy.ResolvePathCaseInsensitive(winMount, "Windows", "System32", "config", "SYSTEM")
			if hiveErr != nil {
				systemHive = filepath.Join(winMount, "Windows", "System32", "config", "SYSTEM")
			}
			if err := deploy.PatchOfflineHostname(ctx, r.host, systemHive, task.AssignedHostname); err != nil {
				return fmt.Errorf("patch offline hostname: %w", err)
			}
		}

		if task.PostInstall.Enabled && task.PostInstall.HasItems() {
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StatePostDeploy,
				ProgressPercent: 96,
				CurrentStep:     "Staging Windows Post-Install drivers & hook",
			})
			pending, err := r.applyPostInstall(ctx, winMount, deploy.PostInstallStageRequest{
				ClientID:  clientID,
				ServerURL: r.serverURL,
				Config:    task.PostInstall,
			})
			if err != nil {
				return err
			}
			postInstallPending = pending
		}
		return nil
	}(); err != nil {
		return false, err
	}

	// Unmounts above have completed before flushing filesystems and syncing RTC.
	if task.SyncRTC && serverUnixTime > 0 {
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StatePostDeploy,
			ProgressPercent: 98,
			CurrentStep:     "Syncing hardware RTC clock",
		})
		adjustedUnix := serverUnixTime
		if !pollReceivedAt.IsZero() {
			elapsed := int64(r.now().Sub(pollReceivedAt).Seconds())
			if elapsed > 0 {
				adjustedUnix += elapsed
			}
		}
		if err := deploy.SyncRTC(ctx, r.host, adjustedUnix); err != nil {
			r.log("[WARN] SyncRTC failed: %v", err)
		}
	}

	if _, err := r.host.Run(ctx, deploy.CommandSpec{Name: "sync"}); err != nil {
		r.log("[WARN] SyncFilesystems failed: %v", err)
	}
	return postInstallPending, nil
}

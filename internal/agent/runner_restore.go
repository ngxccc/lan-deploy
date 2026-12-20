package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

func (r *AgentRunner) runRestoreStage(
	ctx context.Context,
	clientID string,
	task *contract.DeployTask,
	plan *deploy.PartitionPlan,
	rp *deploy.RestorePlan,
	ensurePartitioned func() error,
) error {
	switch rp.Transport {
	case deploy.RestoreTransportMulticastStream:
		if rp.Multicast == nil {
			return errors.New("multicast configuration is missing")
		}
		// Format partitions first so the client joins the multicast wave ready to write at full LAN speed.
		if err := ensurePartitioned(); err != nil {
			return err
		}
		streamBody, err := r.transport.OpenMulticastStream(ctx, clientID, rp.Multicast)
		if err != nil {
			return fmt.Errorf("open native multicast stream: %w", err)
		}
		defer streamBody.Close()

		counter := &countingReader{r: streamBody, started: r.now(), now: r.now}
		cmdSpec, err := rp.BuildStreamCommand(counter)
		if err != nil {
			return fmt.Errorf("build multicast stream command: %w", err)
		}
		r.log("[DEPLOY] Streaming Multicast wave %s (Native Go) directly into %s: %s", rp.Multicast.SessionID, rp.Engine.Name(), cmdSpec.String())
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Multicast streaming %s", rp.ImageFileName),
		})
		if err := r.runEngineWithProgress(ctx, clientID, cmdSpec, 8, 90, "Multicast streaming", counter.MBps); err != nil {
			return fmt.Errorf("multicast image restore failed: %w", err)
		}
		return nil

	case deploy.RestoreTransportHTTPStream:
		streamBody, _, err := r.transport.OpenStream(ctx, r.resolveURL(task.ImageURL))
		if err != nil {
			return fmt.Errorf("open HTTP image stream: %w", err)
		}
		defer streamBody.Close()

		counter := &countingReader{r: streamBody, started: r.now(), now: r.now}
		cmdSpec, err := rp.BuildStreamCommand(counter)
		if err != nil {
			return fmt.Errorf("build HTTP stream command: %w", err)
		}
		if err := ensurePartitioned(); err != nil {
			return err
		}
		r.log("[DEPLOY] Direct HTTP streaming into %s (zero staging): %s", rp.Engine.Name(), cmdSpec.String())
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Streaming %s (zero staging)", rp.ImageFileName),
		})
		if err := r.runEngineWithProgress(ctx, clientID, cmdSpec, 8, 90, "Streaming & restoring", counter.MBps); err != nil {
			return fmt.Errorf("streaming image restore failed: %w", err)
		}
		return nil
	}

	// File-backed restore (SMB zero-copy mount, Multicast file wave, or HTTP download + restore).
	// PartitionBeforeAcquire is computed by deploy.PlanRestore so failed SMB mounts leave the disk untouched,
	// while local-staging transports partition first so low-RAM hosts can stage onto D:.
	if rp.PartitionBeforeAcquire {
		if err := ensurePartitioned(); err != nil {
			return err
		}
	}

	localImagePath, releaseImage, err := r.acquireImage(ctx, clientID, task, plan, rp)
	if err != nil {
		return err
	}
	defer releaseImage()

	selectedPartID := strings.TrimSpace(task.TBIImagePartID)
	if task.Engine == contract.EngineTeraByte && selectedPartID == "" && !r.dryRun {
		if picked, err := r.probeAndSelectTBIPartition(ctx, clientID, rp.BinaryPath, localImagePath); err != nil {
			return err
		} else if picked != "" {
			selectedPartID = picked
		}
	}

	cmdSpec, err := rp.BuildFileCommand(localImagePath)
	if err != nil {
		return fmt.Errorf("build restore command: %w", err)
	}
	if task.Engine == contract.EngineTeraByte && selectedPartID != "" {
		if rebuilt, rerr := (&deploy.TeraByteAdapter{}).BuildCommand(rp.BinaryPath, deploy.RestoreRequest{
			ImagePath:       localImagePath,
			TargetDisk:      plan.DiskPath,
			TargetPartIndex: plan.WindowsPartIndex,
			ImagePartID:     selectedPartID,
			AllowScaleDown:  task.AllowScaleDown,
			ProbedDisks:     nil,
		}); rerr == nil {
			cmdSpec = rebuilt
		}
	}

	if !(task.Engine == contract.EngineTeraByte && strings.EqualFold(selectedPartID, "all")) {
		if err := ensurePartitioned(); err != nil {
			return err
		}
	}

	r.log("[DEPLOY] Running restore: %s", cmdSpec.String())
	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateDeploying,
		ProgressPercent: 30,
		CurrentStep:     fmt.Sprintf("Restoring image (%s)", rp.Engine.Name()),
	})

	err = r.runEngineWithProgress(ctx, clientID, cmdSpec, 30, 90, "Restoring image", nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "source partition not allowed") {
		if retrySpec, changed := stripTeraByteSourcePartArg(cmdSpec); changed {
			r.log("[DEPLOY] Retrying TeraByte restore without --sp: %s", retrySpec.String())
			err = r.runEngineWithProgress(ctx, clientID, retrySpec, 30, 90, "Restoring image", nil)
		}
	}
	if err != nil {
		return fmt.Errorf("image restore failed: %w", err)
	}

	// Release staged image or SMB mount before post-deploy mounting and final sync.
	releaseImage()
	return nil
}

func applyImagelEnv() func() {
	prevTERM, hadTERM := os.LookupEnv("TERM")
	if strings.TrimSpace(prevTERM) == "" {
		_ = os.Setenv("TERM", "linux")
	}
	prevLD, hadLD := os.LookupEnv("LD_LIBRARY_PATH")
	changedLD := false
	if strings.TrimSpace(prevLD) == "" {
		if _, err := os.Stat("/lib/x86_64-linux-gnu/libc.so.6"); err == nil {
			_ = os.Setenv("LD_LIBRARY_PATH", "/lib/x86_64-linux-gnu")
			changedLD = true
		}
	}
	return func() {
		if strings.TrimSpace(prevTERM) == "" {
			if hadTERM {
				_ = os.Setenv("TERM", prevTERM)
			} else {
				_ = os.Unsetenv("TERM")
			}
		}
		if changedLD {
			if hadLD {
				_ = os.Setenv("LD_LIBRARY_PATH", prevLD)
			} else {
				_ = os.Unsetenv("LD_LIBRARY_PATH")
			}
		}
	}
}

func (r *AgentRunner) runEngineWithProgress(
	ctx context.Context,
	clientID string,
	spec deploy.CommandSpec,
	startPct float64,
	endPct float64,
	stepLabel string,
	fallbackSpeed func() float64,
) error {
	var mu sync.Mutex
	var tailLines []string
	lastReport := r.now()
	lastPct := -1.0
	span := endPct - startPct
	if span <= 0 {
		span = 60.0
	}

	if strings.Contains(strings.ToLower(filepath.Base(spec.Name)), "imagel") {
		if strings.TrimSpace(os.Getenv("TERM")) == "" {
			prevTERM, hadTERM := os.LookupEnv("TERM")
			_ = os.Setenv("TERM", "linux")
			defer func() {
				if hadTERM {
					_ = os.Setenv("TERM", prevTERM)
				} else {
					_ = os.Unsetenv("TERM")
				}
			}()
		}
		if strings.TrimSpace(os.Getenv("LD_LIBRARY_PATH")) == "" {
			if _, err := os.Stat("/lib/x86_64-linux-gnu/libc.so.6"); err == nil {
				prevLD, hadLD := os.LookupEnv("LD_LIBRARY_PATH")
				_ = os.Setenv("LD_LIBRARY_PATH", "/lib/x86_64-linux-gnu")
				defer func() {
					if hadLD {
						_ = os.Setenv("LD_LIBRARY_PATH", prevLD)
					} else {
						_ = os.Unsetenv("LD_LIBRARY_PATH")
					}
				}()
			}
		}
	}

	err := r.host.RunStream(ctx, spec, func(line string) {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			mu.Lock()
			tailLines = append(tailLines, trimmed)
			if len(tailLines) > 10 {
				tailLines = tailLines[len(tailLines)-10:]
			}
			mu.Unlock()
		}
		pct, speed, ok := deploy.ParseProgress(line)
		if !ok {
			return
		}
		if speed <= 0 && fallbackSpeed != nil {
			speed = fallbackSpeed()
		}
		mu.Lock()
		shouldSend := pct >= 100 || pct-lastPct >= 2.0 || r.now().Sub(lastReport) >= time.Second
		if shouldSend {
			lastPct = pct
			lastReport = r.now()
		}
		mu.Unlock()
		if shouldSend {
			overall := startPct + (pct/100.0)*span
			_ = r.ReportProgress(ctx, contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateDeploying,
				ProgressPercent: overall,
				SpeedMBps:       speed,
				CurrentStep:     fmt.Sprintf("%s (%.1f%%)", stepLabel, pct),
			})
		}
	})
	if err != nil {
		mu.Lock()
		tail := strings.Join(tailLines, " | ")
		mu.Unlock()
		if tail != "" {
			return fmt.Errorf("%w [output: %s]", err, tail)
		}
	}
	return err
}

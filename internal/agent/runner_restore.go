package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	nicName string,
	ensurePartitioned func() error,
) error {
	var telemetry *deployTelemetrySampler
	if _, isLive := r.host.(*LiveHost); isLive {
		telemetry = newLiveDeployTelemetrySampler(plan.DiskPath, nicName)
	}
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
		defer func() { _ = streamBody.Close() }()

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
		if err := r.runEngineWithProgress(ctx, clientID, cmdSpec, 8, "Multicast streaming", counter, telemetry); err != nil {
			return fmt.Errorf("multicast image restore failed: %w", err)
		}
		return nil

	case deploy.RestoreTransportHTTPStream:
		streamBody, _, err := r.transport.OpenStream(ctx, r.resolveURL(task.ImageURL))
		if err != nil {
			return fmt.Errorf("open HTTP image stream: %w", err)
		}
		defer func() { _ = streamBody.Close() }()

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
		if err := r.runEngineWithProgress(ctx, clientID, cmdSpec, 8, "Streaming & restoring", counter, telemetry); err != nil {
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

	err = r.runEngineWithProgress(ctx, clientID, cmdSpec, 30, "Restoring image", nil, telemetry)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "source partition not allowed") {
		if retrySpec, changed := stripTeraByteSourcePartArg(cmdSpec); changed {
			r.log("[DEPLOY] Retrying TeraByte restore without --sp: %s", retrySpec.String())
			err = r.runEngineWithProgress(ctx, clientID, retrySpec, 30, "Restoring image", nil, telemetry)
		}
	}
	if err != nil {
		return fmt.Errorf("image restore failed: %w", err)
	}

	if task.Engine == contract.EngineTeraByte && strings.EqualFold(selectedPartID, "all") && !r.dryRun && strings.TrimSpace(plan.DiskPath) != "" {
		if _, ppErr := r.host.Run(ctx, deploy.CommandSpec{Name: "partprobe", Args: []string{plan.DiskPath}}); ppErr != nil {
			r.log("[DEPLOY] WARN: partprobe after whole-disk TeraByte restore failed for %s: %v", plan.DiskPath, ppErr)
		}
	}

	// Release staged image or SMB mount before post-deploy mounting and final sync.
	releaseImage()
	return nil
}

func applyImagelEnvWithLibDir(extraLibDir string) func() {
	prevTERM, hadTERM := os.LookupEnv("TERM")
	if strings.TrimSpace(prevTERM) == "" {
		_ = os.Setenv("TERM", "linux")
	}
	prevLD, hadLD := os.LookupEnv("LD_LIBRARY_PATH")
	changedLD := false
	extra := strings.TrimSpace(extraLibDir)
	if extra != "" {
		if strings.TrimSpace(prevLD) == "" {
			_ = os.Setenv("LD_LIBRARY_PATH", extra)
		} else {
			_ = os.Setenv("LD_LIBRARY_PATH", extra+":"+prevLD)
		}
		changedLD = true
	} else if strings.TrimSpace(prevLD) == "" {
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
	stepLabel string,
	netCounter *countingReader,
	telemetry *deployTelemetrySampler,
) error {
	var mu sync.Mutex
	var tailLines []string
	startedAt := r.now()
	if telemetry != nil {
		telemetry.Sample(startedAt)
	}
	lastReport := startedAt
	lastSpeedLog := startedAt
	lastPct := -1.0
	lastPhase := ""
	lastOverall := startPct
	const endPct = 90.0
	span := endPct - startPct
	if span <= 0 {
		span = 60.0
	}

	if strings.Contains(strings.ToLower(filepath.Base(spec.Name)), "imagel") {
		restoreEnv := applyImagelEnvWithLibDir(r.imagel32LibDir)
		defer restoreEnv()
	}

	progressEmit := r.startAsyncProgressEmitter(ctx)
	defer progressEmit.Close()
	err := r.host.RunStream(ctx, spec, func(line string) {
		if trimmed := sanitizeEngineOutputLine(line); trimmed != "" {
			mu.Lock()
			if len(tailLines) == 0 || tailLines[len(tailLines)-1] != trimmed {
				tailLines = append(tailLines, trimmed)
				if len(tailLines) > 10 {
					tailLines = tailLines[len(tailLines)-10:]
				}
			}
			mu.Unlock()
		}
		pct, engineSpeed, ok := deploy.ParseProgress(line)
		if !ok {
			return
		}
		phase, phaseLabel, pStart, pSpan := resolveRestoreProgressPhase(line, stepLabel, startPct, span)
		overall := pStart + (pct/100.0)*pSpan
		now := r.now()
		mu.Lock()
		phaseChanged := phase != "" && phase != lastPhase
		shouldSend := phaseChanged || pct >= 100 || pct-lastPct >= 2.0 ||
			(pct != lastPct && now.Sub(lastReport) >= time.Second) ||
			now.Sub(lastReport) >= DefaultProgressHeartbeatInterval
		shouldLogSpeed := phaseChanged || pct >= 100 || now.Sub(lastSpeedLog) >= transferSpeedLogInterval
		if shouldSend {
			if overall < lastOverall {
				overall = lastOverall
			}
			lastOverall = overall
			lastPct = pct
			lastPhase = phase
			lastReport = now
		}
		if shouldLogSpeed {
			lastSpeedLog = now
		}
		mu.Unlock()

		var (
			netWritten int64
			netInst    float64
			netAvg     float64
		)
		reportedSpeed := engineSpeed
		if netCounter != nil && (shouldSend || shouldLogSpeed) {
			netWritten, netInst, netAvg = netCounter.Sample()
			// Prefer actual per-client network throughput over decompressed disk write speed.
			if netInst > 0 {
				reportedSpeed = netInst
			} else if netAvg > 0 {
				reportedSpeed = netAvg
			}
		}

		if shouldLogSpeed {
			telemetrySuffix := ""
			if telemetry != nil {
				if snap, ok := telemetry.Sample(now); ok {
					if formatted := snap.Format(netCounter == nil); formatted != "" {
						telemetrySuffix = " | " + formatted
					}
				}
			}
			switch {
			case netCounter != nil && engineSpeed > 0:
				r.log("[DEPLOY] %s: %.1f%% | net %.1f MB/s (avg %.1f MB/s, %s) | disk %.1f MB/s%s",
					phaseLabel, pct, netInst, netAvg, formatTransferBytes(netWritten), engineSpeed, telemetrySuffix)
			case netCounter != nil:
				r.log("[DEPLOY] %s: %.1f%% | net %.1f MB/s (avg %.1f MB/s, %s)%s",
					phaseLabel, pct, netInst, netAvg, formatTransferBytes(netWritten), telemetrySuffix)
			case engineSpeed > 0:
				r.log("[DEPLOY] %s: %.1f%% | disk %.1f MB/s%s", phaseLabel, pct, engineSpeed, telemetrySuffix)
			default:
				r.log("[DEPLOY] %s: %.1f%%%s", phaseLabel, pct, telemetrySuffix)
			}
		}

		if shouldSend {
			progressEmit.Emit(contract.ProgressUpdate{
				ClientID:        clientID,
				State:           contract.StateDeploying,
				ProgressPercent: overall,
				SpeedMBps:       reportedSpeed,
				CurrentStep:     fmt.Sprintf("%s (%.1f%%)", phaseLabel, pct),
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
		return err
	}
	if elapsed := r.now().Sub(startedAt); elapsed > 0 {
		if netCounter != nil {
			written, _, avg := netCounter.Sample()
			r.log("[DEPLOY] %s finished: %s received in %s (avg net %.1f MB/s)",
				stepLabel, formatTransferBytes(written), elapsed.Round(time.Second), avg)
		} else {
			r.log("[DEPLOY] %s finished in %s", stepLabel, elapsed.Round(time.Second))
		}
	}
	return nil
}

// resolveRestoreProgressPhase splits wimlib-imagex apply's two 0..100% passes into
// monotonic sub-ranges (Creating files: first 1/6 of span, Extracting file data:
// remaining 5/6) so overall progress never jumps backward from 90% to 30%.
func resolveRestoreProgressPhase(line, defaultLabel string, startPct, span float64) (phase, label string, pStart, pSpan float64) {
	lower := strings.ToLower(line)
	createSpan := span / 6.0
	switch {
	case strings.Contains(lower, "creating files"):
		return "creating", "Creating files", startPct, createSpan
	case strings.Contains(lower, "extracting file data"):
		return "extracting", "Extracting file data", startPct + createSpan, span - createSpan
	default:
		return "", defaultLabel, startPct, span
	}
}

const asyncProgressReportTimeout = 3 * time.Second

type asyncProgressEmitter struct {
	ch   chan contract.ProgressUpdate
	done chan struct{}
}

func (r *AgentRunner) startAsyncProgressEmitter(ctx context.Context) *asyncProgressEmitter {
	e := &asyncProgressEmitter{
		ch:   make(chan contract.ProgressUpdate, 4),
		done: make(chan struct{}),
	}
	go func() {
		defer close(e.done)
		for upd := range e.ch {
			reqCtx, cancel := context.WithTimeout(ctx, asyncProgressReportTimeout)
			_ = r.ReportProgress(reqCtx, upd)
			cancel()
		}
	}()
	return e
}

func (e *asyncProgressEmitter) Emit(upd contract.ProgressUpdate) {
	select {
	case e.ch <- upd:
	default:
		// Replace any stale unsent update with the latest progress frame.
		select {
		case <-e.ch:
		default:
		}
		select {
		case e.ch <- upd:
		default:
		}
	}
}

func (e *asyncProgressEmitter) Close() {
	close(e.ch)
	<-e.done
}

var reANSIEscape = regexp.MustCompile("\x1b(?:\\[[0-9;?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[()][0-9A-Za-z]|[@-Z\\\\-_])")

func sanitizeEngineOutputLine(line string) string {
	cleaned := reANSIEscape.ReplaceAllString(line, "")
	cleaned = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '	' {
			return -1
		}
		return r
	}, cleaned)
	return strings.TrimSpace(cleaned)
}

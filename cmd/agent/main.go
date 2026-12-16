package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

type agentClient struct {
	serverURL string
	http      *http.Client
	workDir   string
	dryRun    bool
}

func main() {
	serverFlag := flag.String("server", "", "LAN Deploy server base URL (e.g. http://192.168.10.1:8080); falls back to server=... in /proc/cmdline")
	dryRunFlag := flag.Bool("dry-run", false, "Run full register -> poll -> simulated deploy -> progress reporting without modifying any disk")
	mockFWFlag := flag.String("mock-firmware", "", "Override detected firmware for dry-run testing (legacy or uefi)")
	mockMACFlag := flag.String("mock-mac", "", "Override detected MAC address for dry-run multi-client testing")
	workDirFlag := flag.String("work-dir", "/tmp/lan-deploy", "Working directory for downloaded plugins, images, and mount points")
	flag.Parse()

	serverURL := normalizeServerURL(*serverFlag)
	if serverURL == "" {
		if raw, err := os.ReadFile("/proc/cmdline"); err == nil {
			serverURL = normalizeServerURL(parseServerFromCmdline(string(raw)))
		}
	}
	if serverURL == "" {
		log.Fatal("server URL is required: pass -server http://<ip>:<port> or kernel cmdline server=<url>")
	}

	if err := os.MkdirAll(*workDirFlag, 0755); err != nil {
		log.Fatalf("create work dir %s: %v", *workDirFlag, err)
	}

	parsedURL, err := url.Parse(serverURL)
	if err != nil {
		log.Fatalf("invalid server URL %q: %v", serverURL, err)
	}

	reg := deploy.ProbeHardware(parsedURL.Hostname())
	if *mockFWFlag != "" {
		switch strings.ToLower(strings.TrimSpace(*mockFWFlag)) {
		case string(protocol.FirmwareLegacy):
			reg.Firmware = protocol.FirmwareLegacy
		case string(protocol.FirmwareUEFI):
			reg.Firmware = protocol.FirmwareUEFI
		default:
			log.Fatalf("invalid -mock-firmware %q: expected legacy or uefi", *mockFWFlag)
		}
	}
	if *dryRunFlag {
		if strings.TrimSpace(*mockMACFlag) != "" {
			reg.MAC = strings.TrimSpace(*mockMACFlag)
		} else if reg.MAC == "" {
			reg.MAC = "02:00:00:00:00:01"
		}
		if reg.IP == "" {
			reg.IP = "127.0.0.1"
		}
		if reg.Model == "" {
			reg.Model = "DryRun Virtual PC"
		}
		reg.Disks = []protocol.DiskInfo{{
			Path:      "/dev/sda",
			Model:     "DryRun Virtual SSD 250GB",
			SizeBytes: 250 * 1000 * 1000 * 1000,
			Transport: "sata",
			Removable: false,
			PartTable: "unknown",
		}}
	}

	log.Printf("[AGENT] Server: %s | DryRun: %v | Firmware: %s | MAC: %s | IP: %s | Disks: %d",
		serverURL, *dryRunFlag, reg.Firmware, reg.MAC, reg.IP, len(reg.Disks))

	client := &agentClient{
		serverURL: serverURL,
		http:      &http.Client{Timeout: 30 * time.Second},
		workDir:   *workDirFlag,
		dryRun:    *dryRunFlag,
	}

	clientID := client.registerWithRetry(reg)
	log.Printf("[AGENT] Registered with server as client ID: %s", clientID)

	task, err := client.pollForTask(clientID)
	if err != nil {
		log.Fatalf("[AGENT] Poll terminated: %v", err)
	}
	log.Printf("[AGENT] Received task %s: image=%s engine=%s disk=%s firmware=%s layout=%s",
		task.TaskID, task.ImageName, task.Engine, task.TargetDisk, task.Firmware, task.LayoutMode)

	if err := client.executeDeployment(clientID, reg, task); err != nil {
		log.Printf("[AGENT] Deployment failed: %v", err)
		_ = client.reportProgress(protocol.ProgressUpdate{
			ClientID:     clientID,
			State:        protocol.StateFailed,
			CurrentStep:  "Failed",
			ErrorMessage: err.Error(),
		})
		os.Exit(1)
	}

	log.Printf("[AGENT] Deployment completed successfully.")
	client.executePostAction(task.PostAction)
}

func parseServerFromCmdline(cmdline string) string {
	for _, tok := range strings.Fields(cmdline) {
		if strings.HasPrefix(tok, "server=") {
			return strings.TrimPrefix(tok, "server=")
		}
	}
	return ""
}

func normalizeServerURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}

func (c *agentClient) resolveURL(ref string) string {
	r := strings.TrimSpace(ref)
	if r == "" {
		return ""
	}
	if strings.HasPrefix(r, "http://") || strings.HasPrefix(r, "https://") {
		return r
	}
	if !strings.HasPrefix(r, "/") {
		r = "/" + r
	}
	return c.serverURL + r
}

func (c *agentClient) registerWithRetry(reg protocol.ClientRegistration) string {
	endpoint := c.serverURL + "/api/clients/register"
	payload, err := json.Marshal(reg)
	if err != nil {
		log.Fatalf("marshal registration: %v", err)
	}

	for {
		resp, err := c.http.Post(endpoint, "application/json", bytes.NewReader(payload))
		if err != nil {
			log.Printf("[AGENT] Register failed (%v), retrying in 3s...", err)
			time.Sleep(3 * time.Second)
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 && readErr == nil {
			var parsed struct {
				ID       string `json:"id"`
				ClientID string `json:"client_id"`
			}
			if err := json.Unmarshal(body, &parsed); err == nil {
				if parsed.ID != "" {
					return parsed.ID
				}
				if parsed.ClientID != "" {
					return parsed.ClientID
				}
			}
			log.Printf("[AGENT] Register response missing client ID: %s, retrying in 3s...", string(body))
		} else {
			log.Printf("[AGENT] Register HTTP %d: %s, retrying in 3s...", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		time.Sleep(3 * time.Second)
	}
}

func (c *agentClient) pollForTask(clientID string) (*protocol.DeployTask, error) {
	endpoint := fmt.Sprintf("%s/api/clients/%s/poll", c.serverURL, url.PathEscape(clientID))
	var lastState protocol.ClientState
	var lastQueuePos int

	for {
		resp, err := c.http.Get(endpoint)
		if err != nil {
			log.Printf("[AGENT] Poll error (%v), retrying in 2s...", err)
			time.Sleep(2 * time.Second)
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 || readErr != nil {
			log.Printf("[AGENT] Poll HTTP %d: %s, retrying in 2s...", resp.StatusCode, strings.TrimSpace(string(body)))
			time.Sleep(2 * time.Second)
			continue
		}

		var poll protocol.PollResponse
		if err := json.Unmarshal(body, &poll); err != nil {
			log.Printf("[AGENT] Invalid poll JSON (%v), retrying in 2s...", err)
			time.Sleep(2 * time.Second)
			continue
		}

		if poll.State != lastState || poll.QueuePosition != lastQueuePos {
			log.Printf("[AGENT] State=%s QueuePosition=%d", poll.State, poll.QueuePosition)
			lastState = poll.State
			lastQueuePos = poll.QueuePosition
		}

		if poll.State == protocol.StateRejected {
			return nil, errors.New("client was rejected by operator")
		}
		if poll.State == protocol.StateCompleted || poll.State == protocol.StateFailed {
			return nil, fmt.Errorf("client already in terminal state: %s", poll.State)
		}
		if poll.Task != nil {
			if poll.Task.ServerUnixTime == 0 && poll.ServerUnixTime > 0 {
				poll.Task.ServerUnixTime = poll.ServerUnixTime
			}
			return poll.Task, nil
		}

		time.Sleep(2 * time.Second)
	}
}

func (c *agentClient) reportProgress(upd protocol.ProgressUpdate) error {
	endpoint := fmt.Sprintf("%s/api/clients/%s/progress", c.serverURL, url.PathEscape(upd.ClientID))
	payload, err := json.Marshal(upd)
	if err != nil {
		return err
	}
	resp, err := c.http.Post(endpoint, "application/json", bytes.NewReader(payload))
	if err != nil {
		log.Printf("[AGENT] Progress POST failed: %v", err)
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *agentClient) selectTargetDisk(reg protocol.ClientRegistration, requestedPath string) (protocol.DiskInfo, error) {
	internal := deploy.SelectInternalDisks(reg.Disks)
	if requestedPath != "" {
		for _, d := range internal {
			if d.Path == requestedPath {
				return d, nil
			}
		}
		for _, d := range reg.Disks {
			if d.Path == requestedPath {
				return d, nil // PlanPartitions will validate removable/USB safety
			}
		}
		return protocol.DiskInfo{}, fmt.Errorf("requested target disk %s not found on client", requestedPath)
	}
	if len(internal) == 0 {
		return protocol.DiskInfo{}, errors.New("no internal non-removable disks detected on client")
	}
	return internal[0], nil
}

func (c *agentClient) executeDeployment(clientID string, reg protocol.ClientRegistration, task *protocol.DeployTask) error {
	fw := task.Firmware
	if fw == "" {
		fw = reg.Firmware
	}

	targetDisk, err := c.selectTargetDisk(reg, task.TargetDisk)
	if err != nil {
		return err
	}

	_ = c.reportProgress(protocol.ProgressUpdate{
		ClientID:        clientID,
		State:           protocol.StateDeploying,
		ProgressPercent: 2,
		CurrentStep:     "Planning disk partitions",
	})

	plan, err := deploy.PlanPartitions(targetDisk, fw, task.LayoutMode, task.CSizeGB, task.AllowScaleDown)
	if err != nil {
		return fmt.Errorf("plan partitions: %w", err)
	}
	if err := deploy.ExecutePlan(plan, c.dryRun, log.Printf); err != nil {
		return fmt.Errorf("execute partition plan: %w", err)
	}

	engine, err := deploy.GetEngine(task.Engine)
	if err != nil {
		return err
	}

	if c.dryRun {
		return c.executeDryRunDeployment(clientID, task, plan, engine)
	}

	// Step 1: Download plugin binary (e.g. imagel) if supplied by server.
	var binaryPath string
	if task.PluginURL != "" {
		_ = c.reportProgress(protocol.ProgressUpdate{
			ClientID:        clientID,
			State:           protocol.StateDeploying,
			ProgressPercent: 5,
			CurrentStep:     "Downloading imaging engine plugin",
		})
		binDir := filepath.Join(c.workDir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			return fmt.Errorf("create plugin bin dir: %w", err)
		}
		binName := filepath.Base(task.PluginURL)
		if binName == "" || binName == "." || binName == "/" {
			binName = "imagel"
		}
		binaryPath = filepath.Join(binDir, binName)
		if err := c.downloadFile(c.resolveURL(task.PluginURL), binaryPath, nil); err != nil {
			return fmt.Errorf("download plugin %s: %w", task.PluginURL, err)
		}
		if err := os.Chmod(binaryPath, 0755); err != nil {
			return fmt.Errorf("chmod plugin %s: %w", binaryPath, err)
		}
	}

	// Step 2: Acquire image via zero-RAM SMB mount (preferred on 2-4GB RAM machines) or HTTP staging.
	imgName := filepath.Base(task.ImageName)
	if imgName == "" || imgName == "." || imgName == "/" {
		imgName = "image.bin"
	}
	var localImagePath string
	if task.SMBShareURL != "" {
		smbMount := filepath.Join(c.workDir, "mnt-smb")
		if err := os.MkdirAll(smbMount, 0755); err != nil {
			return fmt.Errorf("create smb mount dir: %w", err)
		}
		_ = c.reportProgress(protocol.ProgressUpdate{
			ClientID:        clientID,
			State:           protocol.StateDeploying,
			ProgressPercent: 10,
			CurrentStep:     fmt.Sprintf("Mounting SMB share %s", task.SMBShareURL),
		})
		share := strings.TrimPrefix(task.SMBShareURL, "smb:")
		if out, err := exec.Command("mount", "-t", "cifs", share, smbMount, "-o", "guest,ro,vers=2.0").CombinedOutput(); err != nil {
			if out3, err3 := exec.Command("mount", "-t", "cifs", share, smbMount, "-o", "guest,ro").CombinedOutput(); err3 != nil {
				return fmt.Errorf("mount SMB %s failed: %v (%s) / %v (%s)", share, err, strings.TrimSpace(string(out)), err3, strings.TrimSpace(string(out3)))
			}
		}
		defer func() { _ = exec.Command("umount", smbMount).Run() }()
		localImagePath = filepath.Join(smbMount, imgName)
	} else {
		imgDir := filepath.Join(c.workDir, "images")
		if err := os.MkdirAll(imgDir, 0755); err != nil {
			return fmt.Errorf("create image dir: %w", err)
		}
		// Low-RAM protection (e.g. HP Compaq 6000 Pro 2-4GB RAM in tmpfs):
		// if tmpfs lacks space for a large .tbi image and D: partition exists, stage temporarily on D:.
		if task.ImageSizeBytes > 0 && freeBytesAt(imgDir) < uint64(task.ImageSizeBytes)+256*1024*1024 {
			if plan.DataPartPath != "" {
				dataMount := filepath.Join(c.workDir, "mnt-stage-d")
				if err := os.MkdirAll(dataMount, 0755); err != nil {
					return fmt.Errorf("create stage mount dir: %w", err)
				}
				if out, err := exec.Command("ntfs-3g", plan.DataPartPath, dataMount).CombinedOutput(); err != nil {
					return fmt.Errorf("low RAM (%d MB free) and failed to mount D: %s for staging: %w (%s)",
						freeBytesAt(imgDir)/(1024*1024), plan.DataPartPath, err, strings.TrimSpace(string(out)))
				}
				defer func() { _ = exec.Command("umount", dataMount).Run() }()
				imgDir = filepath.Join(dataMount, ".lan-deploy-tmp")
				if err := os.MkdirAll(imgDir, 0755); err != nil {
					return err
				}
				defer os.RemoveAll(imgDir)
				log.Printf("[AGENT] Low RAM detected; staging %s temporarily on D: (%s)", imgName, plan.DataPartPath)
			} else {
				return fmt.Errorf("insufficient RAM/tmpfs space (%d MB free) for %s (%d MB): configure SMBShareURL or use Split C:+D: layout",
					freeBytesAt(imgDir)/(1024*1024), imgName, task.ImageSizeBytes/(1024*1024))
			}
		}
		localImagePath = filepath.Join(imgDir, imgName)

		_ = c.reportProgress(protocol.ProgressUpdate{
			ClientID:        clientID,
			State:           protocol.StateDeploying,
			ProgressPercent: 8,
			CurrentStep:     fmt.Sprintf("Downloading image %s", imgName),
		})

		lastReport := time.Now()
		if err := c.downloadFile(c.resolveURL(task.ImageURL), localImagePath, func(written, total int64, mbps float64) {
			if time.Since(lastReport) < time.Second {
				return
			}
			lastReport = time.Now()
			var pct float64 = 10
			if total > 0 {
				pct = 8 + (float64(written)/float64(total))*22.0 // map download into 8%..30%
			}
			_ = c.reportProgress(protocol.ProgressUpdate{
				ClientID:        clientID,
				State:           protocol.StateDeploying,
				ProgressPercent: pct,
				SpeedMBps:       mbps,
				CurrentStep:     fmt.Sprintf("Downloading %s", imgName),
			})
		}); err != nil {
			return fmt.Errorf("download image: %w", err)
		}
		defer os.Remove(localImagePath)
	}

	// Step 3: Run imaging engine and stream live progress.
	restoreReq := deploy.RestoreRequest{
		ImagePath:       localImagePath,
		TargetDisk:      plan.DiskPath,
		TargetPartPath:  plan.WindowsPartPath,
		TargetPartIndex: plan.WindowsPartIndex,
		ImagePartID:     task.TBIImagePartID,
		AllowScaleDown:  task.AllowScaleDown,
		Firmware:        plan.Firmware,
	}
	cmdBin, cmdArgs, err := engine.BuildCommand(binaryPath, restoreReq)
	if err != nil {
		return fmt.Errorf("build restore command: %w", err)
	}

	log.Printf("[DEPLOY] Running restore: %s %s", cmdBin, strings.Join(cmdArgs, " "))
	_ = c.reportProgress(protocol.ProgressUpdate{
		ClientID:        clientID,
		State:           protocol.StateDeploying,
		ProgressPercent: 30,
		CurrentStep:     fmt.Sprintf("Restoring image (%s)", engine.Name()),
	})

	if err := c.runEngineWithProgress(clientID, engine, cmdBin, cmdArgs); err != nil {
		return fmt.Errorf("image restore failed: %w", err)
	}

	// Step 4: Post-deploy — mount partitions, patch BCD, install bootloader, sync RTC, set hostname.
	_ = c.reportProgress(protocol.ProgressUpdate{
		ClientID:        clientID,
		State:           protocol.StatePostDeploy,
		ProgressPercent: 92,
		CurrentStep:     "Installing bootloader & patching BCD",
	})

	winMount := filepath.Join(c.workDir, "mnt-win")
	espMount := filepath.Join(c.workDir, "mnt-esp")
	if err := os.MkdirAll(winMount, 0755); err != nil {
		return err
	}
	if out, err := exec.Command("ntfs-3g", plan.WindowsPartPath, winMount).CombinedOutput(); err != nil {
		return fmt.Errorf("mount Windows partition %s: %w (%s)", plan.WindowsPartPath, err, strings.TrimSpace(string(out)))
	}
	defer func() {
		_ = exec.Command("umount", winMount).Run()
	}()

	if plan.Firmware == protocol.FirmwareUEFI {
		if err := os.MkdirAll(espMount, 0755); err != nil {
			return err
		}
		if out, err := exec.Command("mount", plan.ESPPartPath, espMount).CombinedOutput(); err != nil {
			return fmt.Errorf("mount ESP %s: %w (%s)", plan.ESPPartPath, err, strings.TrimSpace(string(out)))
		}
		defer func() {
			_ = exec.Command("umount", espMount).Run()
		}()
	}

	if task.BCDTemplateURL != "" {
		templateBytes, err := c.fetchBytes(c.resolveURL(task.BCDTemplateURL))
		if err != nil {
			return fmt.Errorf("download BCD template: %w", err)
		}
		var patchedBCD []byte
		if plan.Firmware == protocol.FirmwareUEFI {
			patchedBCD, err = deploy.PatchUEFIBCD(templateBytes, plan.DiskGUID, plan.WindowsPartGUID)
		} else {
			patchedBCD, err = deploy.PatchLegacyBCD(templateBytes, plan.DiskSignature, plan.WindowsPartStartBytes)
		}
		if err != nil {
			return fmt.Errorf("patch BCD: %w", err)
		}
		if err := deploy.InstallBootloader(plan, winMount, espMount, patchedBCD, false, log.Printf); err != nil {
			return fmt.Errorf("install bootloader: %w", err)
		}
	}

	if task.SyncRTC && task.ServerUnixTime > 0 {
		_ = c.reportProgress(protocol.ProgressUpdate{
			ClientID:        clientID,
			State:           protocol.StatePostDeploy,
			ProgressPercent: 95,
			CurrentStep:     "Syncing hardware RTC clock",
		})
		if err := deploy.SyncRTC(task.ServerUnixTime, false); err != nil {
			log.Printf("[WARN] SyncRTC failed: %v", err)
		}
	}

	if task.AssignedHostname != "" {
		_ = c.reportProgress(protocol.ProgressUpdate{
			ClientID:        clientID,
			State:           protocol.StatePostDeploy,
			ProgressPercent: 97,
			CurrentStep:     fmt.Sprintf("Setting hostname %s", task.AssignedHostname),
		})
		systemHive := filepath.Join(winMount, "Windows", "System32", "config", "SYSTEM")
		if err := deploy.PatchOfflineHostname(systemHive, task.AssignedHostname, false); err != nil {
			return fmt.Errorf("patch offline hostname: %w", err)
		}
	}

	_ = exec.Command("sync").Run()

	_ = c.reportProgress(protocol.ProgressUpdate{
		ClientID:        clientID,
		State:           protocol.StateCompleted,
		ProgressPercent: 100,
		CurrentStep:     "Deployment completed",
	})
	return nil
}

func (c *agentClient) executeDryRunDeployment(
	clientID string,
	task *protocol.DeployTask,
	plan *deploy.PartitionPlan,
	engine deploy.DeployEngine,
) error {
	restoreReq := deploy.RestoreRequest{
		ImagePath:       filepath.Join(c.workDir, "images", filepath.Base(task.ImageName)),
		TargetDisk:      plan.DiskPath,
		TargetPartPath:  plan.WindowsPartPath,
		TargetPartIndex: plan.WindowsPartIndex,
		ImagePartID:     task.TBIImagePartID,
		AllowScaleDown:  task.AllowScaleDown,
		Firmware:        plan.Firmware,
	}
	cmdBin, cmdArgs, err := engine.BuildCommand("", restoreReq)
	if err != nil {
		return err
	}
	log.Printf("[DRY-RUN] Restore command: %s %s", cmdBin, strings.Join(cmdArgs, " "))

	steps := []struct {
		pct   float64
		speed float64
		step  string
		state protocol.ClientState
	}{
		{15, 95.4, fmt.Sprintf("[DRY-RUN] Restoring %s (15%%)", task.ImageName), protocol.StateDeploying},
		{45, 112.8, fmt.Sprintf("[DRY-RUN] Restoring %s (45%%)", task.ImageName), protocol.StateDeploying},
		{75, 118.2, fmt.Sprintf("[DRY-RUN] Restoring %s (75%%)", task.ImageName), protocol.StateDeploying},
		{90, 115.0, fmt.Sprintf("[DRY-RUN] Restoring %s (100%%)", task.ImageName), protocol.StateDeploying},
	}
	for _, s := range steps {
		_ = c.reportProgress(protocol.ProgressUpdate{
			ClientID:        clientID,
			State:           s.state,
			ProgressPercent: s.pct,
			SpeedMBps:       s.speed,
			CurrentStep:     s.step,
		})
		time.Sleep(400 * time.Millisecond)
	}

	_ = c.reportProgress(protocol.ProgressUpdate{
		ClientID:        clientID,
		State:           protocol.StatePostDeploy,
		ProgressPercent: 94,
		CurrentStep:     "[DRY-RUN] Patching BCD & post-deploy",
	})

	if task.BCDTemplateURL != "" {
		if tpl, err := c.fetchBytes(c.resolveURL(task.BCDTemplateURL)); err == nil {
			var patched []byte
			if plan.Firmware == protocol.FirmwareUEFI {
				patched, err = deploy.PatchUEFIBCD(tpl, plan.DiskGUID, plan.WindowsPartGUID)
			} else {
				patched, err = deploy.PatchLegacyBCD(tpl, plan.DiskSignature, plan.WindowsPartStartBytes)
			}
			if err != nil {
				log.Printf("[DRY-RUN][WARN] BCD template patch check: %v", err)
			} else {
				_ = deploy.InstallBootloader(plan, "/mnt/win", "/mnt/esp", patched, true, log.Printf)
			}
		} else {
			log.Printf("[DRY-RUN] Skipping live BCD fetch (%v)", err)
		}
	}

	if task.SyncRTC && task.ServerUnixTime > 0 {
		_ = deploy.SyncRTC(task.ServerUnixTime, true)
		log.Printf("[DRY-RUN] SyncRTC unix=%d", task.ServerUnixTime)
	}
	if task.AssignedHostname != "" {
		if err := deploy.PatchOfflineHostname("", task.AssignedHostname, true); err != nil {
			return fmt.Errorf("validate hostname: %w", err)
		}
		log.Printf("[DRY-RUN] PatchOfflineHostname hostname=%s", task.AssignedHostname)
	}

	_ = c.reportProgress(protocol.ProgressUpdate{
		ClientID:        clientID,
		State:           protocol.StateCompleted,
		ProgressPercent: 100,
		CurrentStep:     "[DRY-RUN] Deployment completed",
	})
	return nil
}

func (c *agentClient) runEngineWithProgress(
	clientID string,
	engine deploy.DeployEngine,
	cmdBin string,
	cmdArgs []string,
) error {
	cmd := exec.Command(cmdBin, cmdArgs...)
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	var mu sync.Mutex
	lastReport := time.Now()
	lastPct := -1.0

	scanStream := func(r io.Reader) {
		scanner := bufio.NewScanner(r)
		scanner.Split(scanLinesOrCR)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			pct, speed, ok := engine.ParseProgress(line)
			if !ok {
				continue
			}
			mu.Lock()
			shouldSend := pct >= 100 || pct-lastPct >= 2.0 || time.Since(lastReport) >= time.Second
			if shouldSend {
				lastPct = pct
				lastReport = time.Now()
			}
			mu.Unlock()
			if shouldSend {
				// Map 0..100% engine progress into overall 30..90% bar.
				overall := 30.0 + (pct * 0.60)
				_ = c.reportProgress(protocol.ProgressUpdate{
					ClientID:        clientID,
					State:           protocol.StateDeploying,
					ProgressPercent: overall,
					SpeedMBps:       speed,
					CurrentStep:     fmt.Sprintf("Restoring image (%.1f%%)", pct),
				})
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); scanStream(stdoutPipe) }()
	go func() { defer wg.Done(); scanStream(stderrPipe) }()

	wg.Wait()
	return cmd.Wait()
}

// scanLinesOrCR splits streams on either '\n' or '\r' so terminal progress bars are parsed live.
func scanLinesOrCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (c *agentClient) fetchBytes(rawURL string) ([]byte, error) {
	resp, err := c.http.Get(rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s returned HTTP %d", rawURL, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func (c *agentClient) downloadFile(rawURL, destPath string, onProgress func(written, total int64, mbps float64)) error {
	dlClient := &http.Client{Timeout: 0} // large images may take many minutes
	resp, err := dlClient.Get(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GET %s returned HTTP %d", rawURL, resp.StatusCode)
	}

	out, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer out.Close()

	buf := make([]byte, 256*1024)
	var written int64
	start := time.Now()
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				return wErr
			}
			written += int64(n)
			if onProgress != nil {
				elapsed := time.Since(start).Seconds()
				var mbps float64
				if elapsed > 0 {
					mbps = (float64(written) / (1024 * 1024)) / elapsed
				}
				onProgress(written, resp.ContentLength, mbps)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return out.Sync()
}

func (c *agentClient) executePostAction(action protocol.PostAction) {
	if c.dryRun {
		log.Printf("[DRY-RUN] PostAction=%s (skipping host power action)", action)
		return
	}
	switch strings.ToLower(strings.TrimSpace(string(action))) {
	case string(protocol.PostActionReboot):
		log.Printf("[AGENT] Executing post-action: reboot")
		_ = exec.Command("reboot", "-f").Run()
	case string(protocol.PostActionShutdown), "poweroff":
		log.Printf("[AGENT] Executing post-action: poweroff")
		_ = exec.Command("poweroff", "-f").Run()
	default:
		log.Printf("[AGENT] PostAction=%s: staying idle", action)
	}
}

func freeBytesAt(path string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return st.Bavail * uint64(st.Bsize)
}

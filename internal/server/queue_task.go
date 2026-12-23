package server

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

// PollClient returns the client's current state, queue position, and full DeployTask when deploying.
// Image metadata is resolved internally from Scanner under the same config snapshot.
func (q *QueueManager) PollClient(clientID string, serverBaseURL string) (contract.PollResponse, error) {
	cfg := q.configStore.Get()

	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return contract.PollResponse{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.LastSeen = now

	resp := contract.PollResponse{
		State:          c.State,
		QueuePosition:  c.QueuePosition,
		ServerUnixTime: now.Unix(),
	}

	if act := q.pendingPower[c.ID]; act != "" {
		resp.PowerAction = act
		delete(q.pendingPower, c.ID)
		q.mu.Unlock()
		return resp, nil
	}

	if sel := q.pendingTBISelection[c.ID]; sel != "" {
		resp.TBISelectedPartID = sel
		delete(q.pendingTBISelection, c.ID)
		c.TBIPartitions = nil
	}

	if c.State == contract.StatePendingApproval {
		resp.ProbeRequest = q.nextProbeDirectiveLocked(c, serverBaseURL, now)
	}

	if c.Registration.Mode == contract.AgentModeCapture {
		if c.State == contract.StateDeploying {
			if ct := q.captureTasks[c.ID]; ct != nil {
				cp := *ct
				if cp.Engine == contract.EnginePartclone && strings.TrimSpace(cp.StreamUploadURL) == "" {
					base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
					if base != "" {
						cp.StreamUploadURL = base + routeCapturesStream + "?name=" + url.QueryEscape(cp.OutputName)
					}
				}
				resp.CaptureTask = &cp
			}
		}
		q.mu.Unlock()
		return resp, nil
	}

	var needPostInstall bool
	var postInstallModel, postInstallBase string
	var clientHasAVX *bool

	if c.State == contract.StateDeploying {
		base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")

		taskID := q.clientTasks[c.ID]
		if taskID == "" {
			q.taskSeq++
			taskID = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
			q.clientTasks[c.ID] = taskID
		}

		bcdRoute := contract.RouteBootBCDLegacy
		if c.Registration.Firmware == contract.FirmwareUEFI {
			bcdRoute = contract.RouteBootBCDUEFI
		}

		var mcTask *contract.MulticastTask
		if assigned, hasMC := q.waves.clientTasks[c.ID]; hasMC && assigned != nil {
			cp := *assigned
			mcTask = &cp
		}

		effMode, effCSize, effCustom := resolveEffectiveLayout(c.LayoutOverride, cfg)

		resp.Task = &contract.DeployTask{
			TaskID:             taskID,
			TargetDisk:         c.TargetDisk,
			AllowRemovableDisk: c.AllowRemovableDisk,
			Firmware:           c.Registration.Firmware,
			LayoutMode:         effMode,
			CSizeGB:            effCSize,
			CustomPartitions:   effCustom,
			AllowScaleDown:     cfg.AllowScaleDown,
			TBIImagePartID:     cfg.TBIImagePartID,
			SyncRTC:            cfg.SyncRTC,
			AssignedHostname:   c.AssignedHostname,
			PostAction:         cfg.PostAction,
			BCDTemplateURL:     base + bcdRoute,
			SMBShareURL:        strings.TrimSpace(cfg.SMBShareURL),
			SMBUsername:        strings.TrimSpace(cfg.SMBUsername),
			SMBPassword:        cfg.SMBPassword,
			Multicast:          mcTask,
		}
		needPostInstall = true
		postInstallModel = c.Registration.Model
		postInstallBase = base
		clientHasAVX = c.Registration.CPUHasAVX
	}

	q.mu.Unlock()

	if needPostInstall && resp.Task != nil {
		var img contract.ImageFile
		if q.scanner != nil && strings.TrimSpace(cfg.ImageName) != "" {
			if found, foundOK := q.scanner.FindImage(cfg.ImageName); foundOK {
				img = found
			}
		}
		imgName := img.Name
		if imgName == "" {
			imgName = cfg.ImageName
		}
		engine := img.Engine
		if engine == "" {
			engine = cfg.Engine
		}
		resp.Task.ImageName = imgName
		resp.Task.ImageSizeBytes = img.SizeBytes
		resp.Task.Engine = engine
		if engine == contract.EngineTeraByte {
			pluginRoute := contract.TeraBytePluginRoute
			if q.scanner != nil {
				pluginRoute = q.scanner.ResolveTeraBytePluginRoute(clientHasAVX)
			}
			resp.Task.PluginURL = postInstallBase + pluginRoute
		}
		if imgName != "" {
			resp.Task.ImageURL = postInstallBase + contract.RouteImagesPrefix + url.PathEscape(imgName)
		}
		resp.Task.PostInstall = q.resolveClientPostInstall(postInstallModel, postInstallBase, cfg)
	}

	return resp, nil
}

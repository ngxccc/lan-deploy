package deploy

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"lan-deploy/internal/protocol"
)

// RestoreTransport identifies how an image is delivered into the imaging engine.
type RestoreTransport string

const (
	RestoreTransportMulticastStream RestoreTransport = "multicast_stream"
	RestoreTransportHTTPStream      RestoreTransport = "http_stream"
	RestoreTransportSMB             RestoreTransport = "smb"
	RestoreTransportMulticastFile   RestoreTransport = "multicast_file"
	RestoreTransportHTTPFile        RestoreTransport = "http_file"
)

const stagingSafetyMarginBytes uint64 = 256 * 1024 * 1024

// RestorePlan captures the resolved imaging engine, transport mode, safe
// partition-before-vs-after ordering invariant, and validated command builders
// for a single deployment task.
type RestorePlan struct {
	Engine                 DeployEngine
	Transport              RestoreTransport
	PartitionBeforeAcquire bool // true only when local file staging may need the newly created D: partition
	ImageFileName          string
	BinaryPath             string
	Request                RestoreRequest
	Multicast              *protocol.MulticastTask
	SMBShareURL            string
}

// PlanRestore resolves the imaging engine, selects the optimal restore transport
// (zero-staging multicast/HTTP streaming, zero-copy SMB mount, multicast file wave,
// or HTTP download), and computes whether the target disk must be partitioned before
// acquiring the image (only when low-RAM local staging may require D:).
func PlanRestore(
	task *protocol.DeployTask,
	plan *PartitionPlan,
	probedDisks []protocol.DiskInfo,
	binaryPath string,
) (*RestorePlan, error) {
	if task == nil {
		return nil, errors.New("plan restore: deploy task is required")
	}
	if plan == nil {
		return nil, errors.New("plan restore: partition plan is required")
	}
	engine, err := GetEngine(task.Engine)
	if err != nil {
		return nil, err
	}

	imgName := filepath.Base(strings.TrimSpace(task.ImageName))
	if imgName == "" || imgName == "." || imgName == "/" {
		imgName = "image.bin"
	}

	_, canStream := engine.(StreamingEngine)
	smbShare := strings.TrimSpace(task.SMBShareURL)

	var transport RestoreTransport
	var partitionBeforeAcquire bool
	switch {
	case task.Multicast != nil && task.Multicast.StreamToEngine && canStream:
		transport = RestoreTransportMulticastStream
		partitionBeforeAcquire = false
	case task.Multicast == nil && smbShare == "" && canStream:
		transport = RestoreTransportHTTPStream
		partitionBeforeAcquire = false
	case task.Multicast == nil && smbShare != "":
		transport = RestoreTransportSMB
		partitionBeforeAcquire = false
	case task.Multicast != nil:
		transport = RestoreTransportMulticastFile
		partitionBeforeAcquire = true
	default:
		transport = RestoreTransportHTTPFile
		partitionBeforeAcquire = true
	}

	return &RestorePlan{
		Engine:                 engine,
		Transport:              transport,
		PartitionBeforeAcquire: partitionBeforeAcquire,
		ImageFileName:          imgName,
		BinaryPath:             binaryPath,
		Request: RestoreRequest{
			ImagePath:       task.ImageName,
			TargetDisk:      plan.DiskPath,
			TargetPartPath:  plan.WindowsPartPath,
			TargetPartIndex: plan.WindowsPartIndex,
			ImagePartID:     task.TBIImagePartID,
			AllowScaleDown:  task.AllowScaleDown,
			Firmware:        plan.Firmware,
			ProbedDisks:     probedDisks,
		},
		Multicast:   task.Multicast,
		SMBShareURL: smbShare,
	}, nil
}

// BuildFileCommand constructs and validates a file-backed restore CommandSpec.
func (p *RestorePlan) BuildFileCommand(localImagePath string) (CommandSpec, error) {
	if p == nil || p.Engine == nil {
		return CommandSpec{}, errors.New("restore plan is incomplete")
	}
	req := p.Request
	req.ImagePath = localImagePath
	spec, err := p.Engine.BuildCommand(p.BinaryPath, req)
	if err != nil {
		return CommandSpec{}, err
	}
	if err := spec.Validate(); err != nil {
		return CommandSpec{}, err
	}
	return spec, nil
}

// BuildStreamCommand constructs and validates a direct-stream restore CommandSpec.
func (p *RestorePlan) BuildStreamCommand(stream io.Reader) (CommandSpec, error) {
	if p == nil || p.Engine == nil {
		return CommandSpec{}, errors.New("restore plan is incomplete")
	}
	se, ok := p.Engine.(StreamingEngine)
	if !ok {
		return CommandSpec{}, fmt.Errorf("engine %q does not support direct streaming", p.Engine.Name())
	}
	spec, err := se.BuildStreamCommand(p.BinaryPath, p.Request, stream)
	if err != nil {
		return CommandSpec{}, err
	}
	if err := spec.Validate(); err != nil {
		return CommandSpec{}, err
	}
	return spec, nil
}

// BuildMulticastStreamCommand constructs and validates a direct multicast streaming pipeline.
func (p *RestorePlan) BuildMulticastStreamCommand() (CommandSpec, error) {
	if p == nil || p.Engine == nil {
		return CommandSpec{}, errors.New("restore plan is incomplete")
	}
	if p.Multicast == nil {
		return CommandSpec{}, errors.New("multicast configuration is missing")
	}
	se, ok := p.Engine.(StreamingEngine)
	if !ok {
		return CommandSpec{}, fmt.Errorf("engine %q does not support multicast streaming", p.Engine.Name())
	}
	spec, err := se.BuildMulticastStreamCommand(p.BinaryPath, p.Request, p.Multicast.PortBase, p.Multicast.ServerIP)
	if err != nil {
		return CommandSpec{}, err
	}
	if err := spec.Validate(); err != nil {
		return CommandSpec{}, err
	}
	return spec, nil
}

// BuildMulticastReceiveCommand constructs and validates a udp-receiver file command for seekable waves.
func (p *RestorePlan) BuildMulticastReceiveCommand(destPath string) (CommandSpec, error) {
	if p == nil || p.Multicast == nil {
		return CommandSpec{}, errors.New("multicast configuration is missing")
	}
	spec, err := BuildMulticastReceiveFileCommand(p.Multicast.PortBase, p.Multicast.ServerIP, destPath)
	if err != nil {
		return CommandSpec{}, err
	}
	if err := spec.Validate(); err != nil {
		return CommandSpec{}, err
	}
	return spec, nil
}

// StagingPlan describes where a file-backed image should be staged on the client.
type StagingPlan struct {
	UseDataPartition bool
	DataMountPoint   string
	StageDir         string
	ImagePath        string
}

// PlanStagingTarget chooses between tmpfs workDir staging and temporary D: partition
// staging on low-RAM hosts, failing cleanly when neither has room for the image.
func PlanStagingTarget(workDir string, freeWorkDirBytes uint64, imageSizeBytes int64, imgName, dataPartPath string) (StagingPlan, error) {
	imgDir := filepath.Join(workDir, "images")
	if imageSizeBytes > 0 && freeWorkDirBytes < uint64(imageSizeBytes)+stagingSafetyMarginBytes {
		if strings.TrimSpace(dataPartPath) == "" {
			return StagingPlan{}, fmt.Errorf("insufficient RAM/tmpfs space (%d MB free) for %s (%d MB): configure SMBShareURL or use Split C:+D: layout",
				freeWorkDirBytes/(1024*1024), imgName, imageSizeBytes/(1024*1024))
		}
		dataMount := filepath.Join(workDir, "mnt-stage-d")
		stageDir := filepath.Join(dataMount, ".lan-deploy-tmp")
		return StagingPlan{
			UseDataPartition: true,
			DataMountPoint:   dataMount,
			StageDir:         stageDir,
			ImagePath:        filepath.Join(stageDir, imgName),
		}, nil
	}

	return StagingPlan{
		UseDataPartition: false,
		StageDir:         imgDir,
		ImagePath:        filepath.Join(imgDir, imgName),
	}, nil
}

package netdiag

import (
	"fmt"
	"net"
	"strings"

	"lan-deploy/internal/mcast"
	"lan-deploy/internal/protocol"
)

const (
	// DefaultHTTPProbeBytes is the default in-RAM active HTTP burst size (2 MiB).
	DefaultHTTPProbeBytes int64 = 2 * 1024 * 1024
	// MaxHTTPProbeBytes caps GET /api/netprobe payload size (16 MiB).
	MaxHTTPProbeBytes int64 = 16 * 1024 * 1024
	// DefaultMulticastProbeBytes is the mini-burst size (~1.5 MiB) for multicast readiness checks.
	DefaultMulticastProbeBytes int64 = 1536 * 1024

	// UnicastThrottleHighUtilPct pauses opening additional Unicast slots when aggregate speed hits >=85% link speed.
	UnicastThrottleHighUtilPct = 85.0
	// UnicastThrottleLowUtilPct resumes opening held Unicast slots when aggregate speed drops below <70% link speed.
	UnicastThrottleLowUtilPct = 70.0
)

// ProbeServerNIC inspects the local server interface matching ifaceName or serverIP
// using pure Go stdlib (Linux sysfs / Windows iphlpapi GetIfEntry2).
func ProbeServerNIC(ifaceName, serverIP string) protocol.ServerNetworkInfo {
	iface := resolveServerInterface(ifaceName, serverIP)
	name := strings.TrimSpace(ifaceName)
	ip := strings.TrimSpace(serverIP)

	info := protocol.ServerNetworkInfo{
		InterfaceName: name,
		IP:            ip,
	}
	if iface != nil {
		if info.InterfaceName == "" {
			info.InterfaceName = iface.Name
		}
		info.MTU = iface.MTU
		info.LinkUp = (iface.Flags & net.FlagUp) != 0
		if info.IP == "" {
			if addrs, err := iface.Addrs(); err == nil {
				for _, a := range addrs {
					if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
						if ip4 := ipNet.IP.To4(); ip4 != nil {
							info.IP = ip4.String()
							break
						}
					}
				}
			}
		}
	}

	probeOSNIC(iface, &info)
	return info
}

func resolveServerInterface(ifaceName, serverIP string) *net.Interface {
	name := strings.TrimSpace(ifaceName)
	if name != "" {
		if iface, err := net.InterfaceByName(name); err == nil && iface != nil {
			return iface
		}
	}
	targetIP := net.ParseIP(strings.TrimSpace(serverIP)).To4()
	if targetIP == nil {
		return nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for i := range ifaces {
		iface := &ifaces[i]
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if ip4 := ipNet.IP.To4(); ip4 != nil && ip4.Equal(targetIP) {
					return iface
				}
			}
		}
	}
	return nil
}

// ComputeAutoMulticastCeilingBps computes the multicast ceiling bitrate in bytes/sec.
// When userMaxBitrate is non-empty, it is strictly respected as the hard ceiling.
// Otherwise, 80% of the lowest known link speed among server and participating clients is used
// (e.g. 100 Mbps -> ~10 MB/s, 1 Gbps -> ~100 MB/s, 2.5 Gbps -> ~250 MB/s), falling back to
// mcast.DefaultMaxBitrateBytesPerSec when link speeds are unknown.
func ComputeAutoMulticastCeilingBps(serverSpeedMbps int, clientSpeedsMbps []int, userMaxBitrate string) (int64, string) {
	if trimmed := strings.TrimSpace(userMaxBitrate); trimmed != "" {
		if bps, err := mcast.ParseBitrate(trimmed); err == nil && bps > 0 {
			return bps, "user_cap"
		}
	}

	minSpeed := 0
	consider := func(mbps int) {
		if mbps <= 0 {
			return
		}
		if minSpeed == 0 || mbps < minSpeed {
			minSpeed = mbps
		}
	}
	consider(serverSpeedMbps)
	for _, s := range clientSpeedsMbps {
		consider(s)
	}
	if minSpeed <= 0 {
		return mcast.DefaultMaxBitrateBytesPerSec, "default"
	}

	// 80% of lowest negotiated link speed in bytes/sec (1 Mbps = 125,000 B/s -> 80% = 100,000 B/s).
	bps := int64(minSpeed) * 100000
	const minFloorBps int64 = 1 * 1024 * 1024   // 1 MB/s (~8 Mbps)
	const maxCapBps int64 = 500 * 1024 * 1024   // 500 MB/s (~4 Gbps) safe upper cap for UDP bursts
	if bps < minFloorBps {
		bps = minFloorBps
	}
	if bps > maxCapBps {
		bps = maxCapBps
	}
	return bps, fmt.Sprintf("auto_%dm", minSpeed)
}

// EvaluateClientNetwork inspects passive NIC telemetry, active HTTP probe metrics,
// and live deploy speed to produce actionable warnings and bottleneck classification.
func EvaluateClientNetwork(
	nic *protocol.NICInfo,
	probe *protocol.ClientNetworkProbe,
	speedMBps float64,
	state protocol.ClientState,
	diskMediaType string,
) (warnings []string, bottleneck string) {
	var totalErrs uint64
	if nic != nil {
		totalErrs = nic.RXErrors + nic.TXErrors + nic.RXDropped + nic.TXDropped
		if nic.SpeedMbps > 0 && nic.SpeedMbps <= 100 {
			warnings = append(warnings, fmt.Sprintf("Card mạng chỉ chạy %d Mbps — có thể kéo chậm đợt bung ảnh (kiểm tra dây cáp/cổng switch).", nic.SpeedMbps))
		}
		if strings.EqualFold(strings.TrimSpace(nic.Duplex), "half") {
			warnings = append(warnings, "Card mạng đang ở chế độ Half-Duplex — dễ xung đột và mất gói tin.")
		}
		if nic.IsWireless {
			warnings = append(warnings, "Máy trạm kết nối qua Wi-Fi — không khuyến nghị cho bung ảnh hoặc Multicast.")
		}
		if nic.MTU > 0 && nic.MTU != 1500 {
			warnings = append(warnings, fmt.Sprintf("MTU card mạng khác chuẩn (%d thay vì 1500) — có thể gây phân mảnh gói UDP.", nic.MTU))
		}
		if totalErrs > 0 {
			warnings = append(warnings, fmt.Sprintf("Phát hiện %d lỗi/rớt gói trên card mạng (%d RX err, %d TX err, %d drop).",
				totalErrs, nic.RXErrors, nic.TXErrors, nic.RXDropped+nic.TXDropped))
		}
	}

	if probe != nil {
		if strings.TrimSpace(probe.Error) != "" {
			warnings = append(warnings, fmt.Sprintf("Đo đường truyền thất bại: %s", strings.TrimSpace(probe.Error)))
		} else {
			if probe.RTTMs > 20 {
				warnings = append(warnings, fmt.Sprintf("Độ trễ mạng LAN cao (RTT %.1f ms) — nghi switch quá tải hoặc nhiều hop.", probe.RTTMs))
			}
			if nic != nil && nic.SpeedMbps >= 1000 && probe.ThroughputMbps > 0 && probe.ThroughputMbps < 150 {
				warnings = append(warnings, fmt.Sprintf("Card mạng báo 1 Gbps nhưng băng thông thực tế chỉ đạt %.0f Mbps — nghi switch hoặc cáp uplink bị giới hạn 100 Mbps.", probe.ThroughputMbps))
			} else if probe.ThroughputMbps > 0 && probe.ThroughputMbps < 80 {
				warnings = append(warnings, fmt.Sprintf("Băng thông đo thực tế thấp (%.0f Mbps).", probe.ThroughputMbps))
			}
		}
	}

	if state == protocol.StateDeploying && speedMBps > 0 {
		speedMbps := speedMBps * 8.0
		switch {
		case nic != nil && nic.SpeedMbps > 0 && nic.SpeedMbps <= 100 && speedMbps >= float64(nic.SpeedMbps)*0.65:
			bottleneck = "network"
		case totalErrs >= 5:
			bottleneck = "network"
		case probe != nil && probe.Error == "" && probe.ThroughputMbps > 0 && speedMbps >= probe.ThroughputMbps*0.82:
			bottleneck = "network"
		case nic != nil && nic.SpeedMbps >= 1000 && speedMBps < 25 && strings.EqualFold(diskMediaType, "hdd") && totalErrs == 0:
			bottleneck = "disk"
		case nic != nil && nic.SpeedMbps >= 1000 && probe != nil && probe.Error == "" && probe.ThroughputMbps >= 400 && speedMBps < 25 && totalErrs == 0:
			bottleneck = "disk"
		}
	}

	return warnings, bottleneck
}

// EvaluateServerAlerts generates structured, prioritized alerts for the Overview Network Health bar.
func EvaluateServerAlerts(
	srv protocol.ServerNetworkInfo,
	mcProbe protocol.MulticastProbeReport,
	mcStatus protocol.MulticastStatus,
	clients []protocol.ClientStatus,
	throttled bool,
	throttleReason string,
) []protocol.NetworkAlert {
	alerts := make([]protocol.NetworkAlert, 0)

	if srv.IsWireless {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "warn",
			Code:       "server_wifi",
			Message:    fmt.Sprintf("Máy chủ đang phát qua Wi-Fi (%s).", srv.InterfaceName),
			Suggestion: "Cắm dây mạng Ethernet 1 Gbps cho máy chủ để ổn định PXE và Multicast.",
		})
	}
	if srv.SpeedMbps > 0 && srv.SpeedMbps <= 100 {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "warn",
			Code:       "server_100m",
			Message:    fmt.Sprintf("Card mạng máy chủ (%s) chỉ đạt %d Mbps.", srv.InterfaceName, srv.SpeedMbps),
			Suggestion: "Kiểm tra dây cáp Cat5e/Cat6 hoặc cổng switch Gigabit; Auto-Tune sẽ tự giới hạn băng thông phù hợp.",
		})
	}
	if strings.EqualFold(strings.TrimSpace(srv.Duplex), "half") {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "error",
			Code:       "server_half_duplex",
			Message:    fmt.Sprintf("Card mạng máy chủ (%s) đang chạy Half-Duplex.", srv.InterfaceName),
			Suggestion: "Đổi dây mạng hoặc bật Auto-Negotiation Full-Duplex trên cổng switch.",
		})
	}
	if srvErrs := srv.RXErrors + srv.TXErrors + srv.RXDropped + srv.TXDropped; srvErrs > 0 {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "warn",
			Code:       "server_nic_errors",
			Message:    fmt.Sprintf("Card mạng máy chủ ghi nhận %d lỗi/rớt gói.", srvErrs),
			Suggestion: "Kiểm tra cáp mạng máy chủ hoặc driver card mạng.",
		})
	}

	if !mcProbe.SocketOK && strings.TrimSpace(mcProbe.SocketError) != "" {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "error",
			Code:       "multicast_socket_error",
			Message:    "Không mở được socket Multicast trên máy chủ: " + mcProbe.SocketError,
			Suggestion: "Kiểm tra tường lửa Windows Firewall hoặc chọn lại card mạng LAN cho máy chủ.",
		})
	} else if mcProbe.Status == "unsupported" {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "error",
			Code:       "multicast_unsupported",
			Message:    mcProbe.Summary,
			Suggestion: mcProbe.Recommendation,
		})
	} else if mcProbe.Status == "degraded" {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "warn",
			Code:       "multicast_degraded",
			Message:    mcProbe.Summary,
			Suggestion: mcProbe.Recommendation,
		})
	}

	if mcStatus.Active && mcStatus.RetransmitRatePct >= 5.0 {
		msg := fmt.Sprintf("Đợt Multicast %s có tỉ lệ phát lại cao (%.1f%%).", mcStatus.SessionID, mcStatus.RetransmitRatePct)
		suggestion := "AIMD đang tự hạ tốc độ phát; kiểm tra máy gây NACK nhiều nhất để loại khỏi đợt nếu cần."
		if mcStatus.TopNackClientName != "" {
			msg += fmt.Sprintf(" Máy NACK cao nhất: %s (%d gói).", mcStatus.TopNackClientName, mcStatus.TopNackCount)
		}
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "warn",
			Code:       "multicast_high_retransmit",
			ClientID:   mcStatus.TopNackClientID,
			Message:    msg,
			Suggestion: suggestion,
		})
	}

	if throttled {
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "info",
			Code:       "unicast_throttled",
			Message:    throttleReason,
			Suggestion: "Slot mới sẽ tự mở ngay khi băng thông hạ dưới 70%, hoặc tắt Auto-Tune nếu muốn ép chạy tối đa.",
		})
	}

	slowClients := 0
	var firstSlowID, firstSlowName string
	for _, c := range clients {
		if c.State == protocol.StateCompleted || c.State == protocol.StateRejected {
			continue
		}
		if c.Registration.NIC != nil && c.Registration.NIC.SpeedMbps > 0 && c.Registration.NIC.SpeedMbps <= 100 {
			slowClients++
			if firstSlowID == "" {
				firstSlowID = c.ID
				firstSlowName = c.DisplayName
				if firstSlowName == "" {
					firstSlowName = c.ID
				}
			}
		}
	}
	if slowClients > 0 {
		msg := fmt.Sprintf("Phát hiện %d máy trạm đang chạy link ≤ 100 Mbps (ví dụ: %s).", slowClients, firstSlowName)
		alerts = append(alerts, protocol.NetworkAlert{
			Severity:   "warn",
			Code:       "slow_clients_detected",
			ClientID:   firstSlowID,
			Message:    msg,
			Suggestion: "Nên kiểm tra cáp mạng hoặc tách riêng các máy 100 Mbps khỏi đợt Multicast 1 Gbps.",
		})
	}

	return alerts
}

// ClassifyMulticastProbe summarizes per-client multicast mini-burst results and server NIC status
// into a 3-level readiness verdict ("good", "degraded", "unsupported").
func ClassifyMulticastProbe(
	srv protocol.ServerNetworkInfo,
	socketOK bool,
	socketErr string,
	results []protocol.MulticastProbeClientResult,
) protocol.MulticastProbeReport {
	report := protocol.MulticastProbeReport{
		SocketOK:     socketOK,
		SocketError:  strings.TrimSpace(socketErr),
		TotalClients: len(results),
		Clients:      results,
	}

	if !socketOK {
		report.Status = "unsupported"
		report.Summary = "Máy chủ không mở được kết nối phát UDP Multicast."
		report.Recommendation = "Kiểm tra Windows Firewall / tường lửa mạng LAN và đảm bảo đã chọn đúng card mạng Ethernet."
		return report
	}

	if len(results) == 0 {
		if srv.IsWireless || (srv.SpeedMbps > 0 && srv.SpeedMbps <= 100) || strings.EqualFold(srv.Duplex, "half") {
			report.Status = "degraded"
			if srv.IsWireless {
				report.Summary = "Socket Multicast mở được, nhưng máy chủ đang kết nối Wi-Fi."
				report.Recommendation = "Chuyển máy chủ sang cáp mạng Ethernet 1 Gbps rồi kiểm tra lại cùng máy trạm."
			} else {
				report.Summary = fmt.Sprintf("Socket Multicast mở được, nhưng NIC máy chủ chỉ đạt %d Mbps (%s).", srv.SpeedMbps, srv.Duplex)
				report.Recommendation = "Nâng cáp/cổng switch máy chủ lên 1 Gbps Full-Duplex để phát Multicast tốc độ cao."
			}
			return report
		}
		report.Status = "unknown"
		report.Summary = "Socket Multicast trên máy chủ sẵn sàng — cần ít nhất 1 máy trạm đang chờ để đo truyền thực tế."
		report.Recommendation = "Khởi động PXE ít nhất 1 máy trạm rồi bấm 'Kiểm tra Multicast' để đo tỉ lệ mất gói qua switch."
		return report
	}

	var (
		reachable     int
		totalLoss     float64
		maxLoss       float64
		minThroughput float64
		hasSlowLink   bool
	)
	for i := range results {
		r := &results[i]
		if r.LinkSpeedMbps > 0 && r.LinkSpeedMbps <= 100 {
			hasSlowLink = true
		}
		if r.Error == "" && r.PacketsReceived > 0 {
			reachable++
			totalLoss += r.LossPercent
			if r.LossPercent > maxLoss {
				maxLoss = r.LossPercent
			}
			if r.ThroughputMbps > 0 && (minThroughput == 0 || r.ThroughputMbps < minThroughput) {
				minThroughput = r.ThroughputMbps
			}
			switch {
			case r.LossPercent > 5.0:
				r.Status = "unsupported"
			case r.LossPercent >= 1.0 || (r.LinkSpeedMbps > 0 && r.LinkSpeedMbps <= 100):
				r.Status = "degraded"
			default:
				r.Status = "good"
			}
		} else {
			r.Status = "unsupported"
			r.LossPercent = 100
		}
	}

	report.ReachableClients = reachable
	report.MinThroughputMbps = minThroughput
	if reachable > 0 {
		report.AvgLossPercent = totalLoss / float64(reachable)
	} else {
		report.AvgLossPercent = 100
	}

	switch {
	case reachable == 0:
		report.Status = "unsupported"
		report.Summary = fmt.Sprintf("0/%d máy nhận được gói Multicast — đường truyền hoặc tường lửa đang chặn UDP Multicast.", len(results))
		report.Recommendation = "Kiểm tra Windows Firewall (mở UDP cổng Multicast), cài đặt IGMP Snooping trên switch, hoặc dùng Unicast HTTP/SMB."
	case reachable < len(results) || maxLoss > 5.0:
		report.Status = "unsupported"
		report.Summary = fmt.Sprintf("Multicast không ổn định (%d/%d máy nhận được, mất gói tối đa %.1f%%).", reachable, len(results), maxLoss)
		report.Recommendation = "Switch/router đang làm rớt gói Multicast nặng — nên kiểm tra IGMP Snooping hoặc chuyển sang HTTP/SMB."
	case maxLoss >= 1.0 || hasSlowLink || srv.IsWireless || (srv.SpeedMbps > 0 && srv.SpeedMbps <= 100) || strings.EqualFold(srv.Duplex, "half"):
		report.Status = "degraded"
		reason := fmt.Sprintf("mất gói trung bình %.1f%%", report.AvgLossPercent)
		if hasSlowLink || (srv.SpeedMbps > 0 && srv.SpeedMbps <= 100) {
			reason = "có máy/server chạy link ≤ 100 Mbps"
		} else if srv.IsWireless {
			reason = "máy chủ dùng Wi-Fi"
		}
		report.Summary = fmt.Sprintf("Multicast hoạt động nhưng có rủi ro (%d/%d máy nhận, %s).", reachable, len(results), reason)
		report.Recommendation = "Giữ bật Auto-Tune AIMD để tự hạ tốc độ phát hoặc tách riêng máy 100 Mbps trước khi chạy đợt."
	default:
		report.Status = "good"
		report.Summary = fmt.Sprintf("Hỗ trợ Multicast tốt (%d/%d máy nhận sạch, mất gói %.1f%%, tốc độ thấp nhất %.0f Mbps).",
			reachable, len(results), report.AvgLossPercent, minThroughput)
		report.Recommendation = "Đường truyền sẵn sàng phát Multicast đồng loạt tốc độ cao."
	}
	return report
}

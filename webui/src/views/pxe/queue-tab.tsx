import { CheckCircle2, Cpu, FileText, Loader2, Radio, XCircle } from "lucide-react";
import {
  Alert,
  AlertDescription,
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Progress,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { CLIENT_STATE_LABELS, formatBytes } from "@/lib/api";
import type { PXEClientAction } from "@/lib/server-client";
import type {
  ClientStatus,
  MulticastProbeReport,
  MulticastProbeStatus,
  ServerSnapshot,
} from "@/types/api";

interface PXEQueueTabProps {
  snapshot: ServerSnapshot;
  selectedDisks: Record<string, string>;
  probingMulticast?: boolean;
  onSelectDisk: (clientId: string, diskPath: string) => void;
  onApproveClient: (client: ClientStatus) => void;
  onApproveAll: () => void;
  onClientAction: (client: ClientStatus, action: PXEClientAction) => void;
  onInspectHardware: (client: ClientStatus) => void;
  onOpenLogs: (client: ClientStatus) => void;
  onMulticastAction: (
    endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe",
    label: string
  ) => void;
}

const PROBE_STATUS_META: Record<
  MulticastProbeStatus,
  { label: string; variant: "default" | "secondary" | "destructive" | "outline" }
> = {
  good: { label: "Tốt · Sẵn sàng", variant: "default" },
  degraded: { label: "Hạn chế", variant: "secondary" },
  unsupported: { label: "Bị chặn / Không hỗ trợ", variant: "destructive" },
  running: { label: "Đang đo...", variant: "outline" },
  unknown: { label: "Chưa đo được trên máy trạm", variant: "outline" },
};

function hasProbeResult(probe?: MulticastProbeReport): probe is MulticastProbeReport {
  if (!probe) return false;
  return Boolean(
    probe.checked_at ||
      (probe.status && probe.status !== "unknown") ||
      probe.summary ||
      probe.socket_error ||
      (probe.clients && probe.clients.length > 0)
  );
}

function formatProbeTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString("vi-VN", { hour12: false });
}

export function PXEQueueTab({
  snapshot,
  selectedDisks,
  probingMulticast = false,
  onSelectDisk,
  onApproveClient,
  onApproveAll,
  onClientAction,
  onInspectHardware,
  onOpenLogs,
  onMulticastAction,
}: PXEQueueTabProps) {
  const clients = snapshot.clients ?? [];
  const mc = snapshot.multicast;
  const mcProbe = snapshot.network?.multicast_probe;
  const isProbing = probingMulticast || mcProbe?.status === "running";
  const showProbeReport = hasProbeResult(mcProbe);
  const probeMeta = mcProbe
    ? (PROBE_STATUS_META[mcProbe.status] ?? { label: mcProbe.status, variant: "outline" as const })
    : null;
  const pendingCount = clients.filter((c) => c.state === "pending_approval").length;

  return (
    <div className="space-y-4">
      {(mc.active || mc.waiting_clients > 0) && (
        <Alert>
          <Radio className="size-4" />
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
            <span>
              Đợt Multicast ({mc.image_name || snapshot.config.image_name || "PXE"}):{" "}
              <strong>{mc.active ? mc.active_clients : mc.waiting_clients}</strong> máy tham gia ·{" "}
              {!mc.active
                ? `Đang chờ gom máy (${mc.waiting_clients} máy chờ)`
                : `${(mc.total_bytes ?? 0) > 0 ? Math.round(((mc.bytes_sent ?? 0) / (mc.total_bytes ?? 1)) * 100) : 0}% (${(mc.speed_mbps || 0).toFixed(1)} MB/s${(mc.retransmit_rate_pct ?? 0) > 0 ? ` · retransmit ${mc.retransmit_rate_pct?.toFixed(1)}%` : ""})`}
              {mc.last_error ? ` · Lỗi: ${mc.last_error}` : ""}
            </span>
            <div className="flex gap-2">
              {!mc.active && mc.waiting_clients > 0 && (
                <Button
                  size="sm"
                  onClick={() =>
                    onMulticastAction("/api/multicast/start", "Đã phát sóng Multicast ngay")
                  }
                >
                  Phát sóng ngay
                </Button>
              )}
              <Button
                size="sm"
                variant="destructive"
                onClick={() =>
                  onMulticastAction("/api/multicast/cancel", "Đã hủy đợt Multicast")
                }
              >
                Hủy đợt
              </Button>
            </div>
          </AlertDescription>
        </Alert>
      )}

      {showProbeReport && probeMeta && (
        <Alert variant={mcProbe.status === "unsupported" ? "destructive" : "default"}>
          {mcProbe.status === "running" ? (
            <Loader2 className="size-4 animate-spin" />
          ) : (
            <Radio className="size-4" />
          )}
          <AlertDescription className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium text-foreground">Kết quả đo Multicast</span>
                <Badge variant={probeMeta.variant}>{probeMeta.label}</Badge>
                {mcProbe.checked_at && (
                  <span className="font-mono text-xs text-muted-foreground">
                    {formatProbeTime(mcProbe.checked_at)}
                  </span>
                )}
              </div>
              {(mcProbe.total_clients ?? 0) > 0 && (
                <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-muted-foreground">
                  <span>
                    Nhận gói: {mcProbe.reachable_clients ?? 0}/{mcProbe.total_clients} máy
                  </span>
                  <span>Mất gói TB: {(mcProbe.avg_loss_percent ?? 0).toFixed(1)}%</span>
                  {(mcProbe.min_throughput_mbps ?? 0) > 0 && (
                    <span>
                      Tốc độ thấp nhất: {(mcProbe.min_throughput_mbps ?? 0).toFixed(1)} MB/s
                    </span>
                  )}
                </div>
              )}
            </div>

            {mcProbe.summary && (
              <div className="text-sm text-foreground break-words">{mcProbe.summary}</div>
            )}

            {mcProbe.socket_error && (
              <div className="font-mono text-xs text-destructive break-words">
                Lỗi socket: {mcProbe.socket_error}
              </div>
            )}

            {mcProbe.recommendation && (
              <div className="text-xs text-muted-foreground break-words">
                Khuyến nghị: {mcProbe.recommendation}
              </div>
            )}

            {mcProbe.clients && mcProbe.clients.length > 0 && (
              <div className="overflow-x-auto border-t border-border pt-2">
                <table className="w-full text-left text-xs">
                  <thead>
                    <tr className="text-muted-foreground">
                      <th className="py-1 pr-3 font-medium">Máy trạm</th>
                      <th className="py-1 pr-3 font-medium">Link</th>
                      <th className="py-1 pr-3 font-medium">Gói nhận</th>
                      <th className="py-1 pr-3 font-medium">Mất gói</th>
                      <th className="py-1 pr-3 font-medium">Tốc độ</th>
                      <th className="py-1 pr-3 font-medium">RTT</th>
                      <th className="py-1 font-medium">Kết quả</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border/60">
                    {mcProbe.clients.map((pc) => {
                      const cMeta = pc.status
                        ? PROBE_STATUS_META[pc.status]
                        : { label: "Chờ", variant: "outline" as const };
                      return (
                        <tr key={pc.client_id}>
                          <td className="py-1.5 pr-3 font-medium text-foreground">
                            {pc.display_name || pc.client_id}
                          </td>
                          <td className="py-1.5 pr-3 font-mono text-muted-foreground">
                            {pc.link_speed_mbps ? `${pc.link_speed_mbps} Mbps` : "--"}
                          </td>
                          <td className="py-1.5 pr-3 font-mono text-muted-foreground">
                            {pc.packets_sent
                              ? `${pc.packets_received ?? 0}/${pc.packets_sent}`
                              : "--"}
                          </td>
                          <td className="py-1.5 pr-3 font-mono text-muted-foreground">
                            {pc.loss_percent.toFixed(1)}%
                          </td>
                          <td className="py-1.5 pr-3 font-mono text-muted-foreground">
                            {pc.throughput_mbps ? `${pc.throughput_mbps.toFixed(1)} MB/s` : "--"}
                          </td>
                          <td className="py-1.5 pr-3 font-mono text-muted-foreground">
                            {pc.rtt_ms ? `${pc.rtt_ms.toFixed(1)} ms` : "--"}
                          </td>
                          <td className="py-1.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant={cMeta.variant} className="text-[10px]">
                                {cMeta.label}
                              </Badge>
                              {pc.error && (
                                <span className="text-destructive break-words">{pc.error}</span>
                              )}
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </AlertDescription>
        </Alert>
      )}

      <Card>
        <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div>
            <CardTitle className="text-base">
              Hàng đợi máy trạm PXE ({snapshot.active_slots}/{snapshot.max_slots} luồng đang chạy)
            </CardTitle>
            <CardDescription>
              Ảnh đang chọn:{" "}
              <strong className="text-foreground">{snapshot.config.image_name || "Chưa chọn"}</strong>{" "}
              · Phân vùng: <code>{snapshot.config.layout_mode}</code> · Post-Install:{" "}
              {snapshot.config.post_install?.enabled ? "Bật" : "Tắt"}
            </CardDescription>
          </div>
          <div className="flex flex-wrap gap-2">
            <Button
              size="sm"
              variant="outline"
              disabled={!mc.available || isProbing}
              title={!mc.available ? mc.notes || "Multicast chưa sẵn sàng trên máy chủ này" : undefined}
              onClick={() =>
                onMulticastAction("/api/multicast/probe", "Đã chạy kiểm tra sẵn sàng Multicast")
              }
            >
              {isProbing ? (
                <Loader2 className="mr-1.5 size-3.5 animate-spin" />
              ) : (
                <Radio className="mr-1.5 size-3.5" />
              )}
              {isProbing ? "Đang đo Multicast..." : "Đo Multicast"}
            </Button>
            <Button size="sm" disabled={pendingCount === 0} onClick={onApproveAll}>
              <CheckCircle2 className="mr-1.5 size-4" />
              Duyệt tất cả ({pendingCount})
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          {clients.length === 0 ? (
            <EmptyState>
              Chưa có máy trạm nào boot vào PXE. Khởi động máy trạm bằng Network Boot (F12) để máy tự đăng ký vào hàng đợi.
            </EmptyState>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead>
                  <tr className="border-b border-border text-xs text-muted-foreground">
                    <th className="py-2 pr-3">Máy / MAC / IP</th>
                    <th className="py-2 pr-3">Ổ đĩa đích</th>
                    <th className="py-2 pr-3">Trạng thái</th>
                    <th className="py-2 text-right">Thao tác</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {clients.map((c) => {
                    const stMeta = CLIENT_STATE_LABELS[c.state] ?? {
                      label: c.state,
                      variant: "outline" as const,
                    };
                    const disks = c.registration.disks ?? [];
                    const curDisk =
                      selectedDisks[c.id] || c.target_disk || disks[0]?.path || "";
                    return (
                      <tr key={c.id} className="hover:bg-muted/30">
                        <td className="py-2.5 pr-3">
                          <div className="flex items-center gap-2">
                            <span className="font-medium">
                              {c.display_name || c.assigned_hostname || c.id}
                            </span>
                            <Badge variant="outline" className="text-[10px]">
                              {c.registration.firmware?.toUpperCase() || "PXE"}
                            </Badge>
                            {c.short_code && (
                              <Badge variant="secondary" className="font-mono text-[10px]">
                                #{c.short_code}
                              </Badge>
                            )}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground">
                            {c.registration.ip} · {c.registration.mac}
                          </div>
                        </td>
                        <td className="py-2.5 pr-3">
                          {["pending_approval", "failed", "rejected"].includes(c.state) && disks.length > 0 ? (
                            (() => {
                              const curDiskInfo = disks.find((d) => d.path === curDisk);
                              const curDiskLabel = curDiskInfo
                                ? `${curDiskInfo.path} · ${formatBytes(curDiskInfo.size_bytes)} (${curDiskInfo.model || curDiskInfo.transport})${curDiskInfo.removable ? " [USB]" : ""}`
                                : curDisk || "--";
                              return (
                                <Select
                                  value={curDisk}
                                  onValueChange={(v) => {
                                    if (v) onSelectDisk(c.id, v);
                                  }}
                                >
                                  <SelectTrigger size="sm" className="max-w-[240px] text-xs">
                                    <SelectValue>{curDiskLabel}</SelectValue>
                                  </SelectTrigger>
                                  <SelectContent>
                                    {disks.map((d) => (
                                      <SelectItem key={d.path} value={d.path} className="text-xs">
                                        {d.path} · {formatBytes(d.size_bytes)} ({d.model || d.transport})
                                        {d.removable ? " [USB]" : ""}
                                      </SelectItem>
                                    ))}
                                  </SelectContent>
                                </Select>
                              );
                            })()
                          ) : (
                            <span className="font-mono text-xs">{c.target_disk || "--"}</span>
                          )}
                        </td>
                        <td className="py-2.5 pr-3">
                          <div className="flex items-center gap-2">
                            <Badge variant={stMeta.variant}>{stMeta.label}</Badge>
                            {c.speed_mbps > 0 && (
                              <span className="font-mono text-xs text-muted-foreground">
                                {c.speed_mbps.toFixed(1)} MB/s
                              </span>
                            )}
                          </div>
                          {["deploying", "post_deploy", "post_install"].includes(c.state) && (
                            <div className="mt-1.5 flex items-center gap-2">
                              <Progress
                                value={Math.round(c.progress_percent || 0)}
                                className="h-1.5 w-36"
                              />
                              <span className="font-mono text-[11px] tabular-nums">
                                {Math.round(c.progress_percent || 0)}%
                              </span>
                            </div>
                          )}
                          {c.current_step && (
                            <div className="mt-0.5 max-w-lg break-words whitespace-pre-wrap text-xs text-muted-foreground">
                              {c.current_step}
                            </div>
                          )}
                          {c.capacity_error && (
                            <div className="mt-0.5 text-xs text-destructive">
                              {c.capacity_error}
                            </div>
                          )}
                          {c.warnings && c.warnings.length > 0 && (
                            <div className="mt-0.5 text-xs text-amber-500">
                              {c.warnings.join(" · ")}
                            </div>
                          )}
                          {c.error_message && (
                            <div
                              title={c.error_message}
                              className="mt-0.5 max-w-lg break-words whitespace-pre-wrap text-xs text-destructive"
                            >
                              {c.error_message}
                            </div>
                          )}
                        </td>
                        <td className="py-2.5 text-right">
                          <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                            <Button
                              size="sm"
                              variant="ghost"
                              onClick={() => onInspectHardware(c)}
                              title="Xem phần cứng"
                            >
                              <Cpu className="size-3.5" />
                            </Button>
                            {["pending_approval", "failed", "rejected"].includes(c.state) && (
                              <Button size="sm" onClick={() => onApproveClient(c)}>
                                {c.state === "pending_approval" ? "Duyệt" : "Duyệt lại"}
                              </Button>
                            )}
                            {c.state === "pending_approval" && (
                              <Button
                                size="sm"
                                variant="outline"
                                onClick={() => onClientAction(c, "reject")}
                              >
                                Từ chối
                              </Button>
                            )}
                            {["deploying", "queued", "post_deploy", "post_install"].includes(c.state) && (
                              <Button
                                size="sm"
                                variant="destructive"
                                onClick={() => onClientAction(c, "cancel")}
                              >
                                <XCircle className="mr-1 size-3.5" />
                                Hủy
                              </Button>
                            )}
                            {c.has_postinstall_log && (
                              <Button
                                size="sm"
                                variant="outline"
                                onClick={() => onOpenLogs(c)}
                              >
                                <FileText className="mr-1 size-3.5" />
                                Log
                              </Button>
                            )}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

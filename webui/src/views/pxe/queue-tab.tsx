import { useState } from "react";
import { Activity, Ban, CheckCircle2, Cpu, FileText, HardDriveDownload, Loader2, MoreHorizontal, Plus, Power, Radio, RotateCw, SlidersHorizontal, Split, Trash2, XCircle } from "lucide-react";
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
  Checkbox,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Input,
  Label,
  Progress,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { apiRequest, CLIENT_STATE_LABELS, formatBytes } from "@/lib/api";
import type { PXEClientAction } from "@/lib/server-client";
import type {
  ClientLayoutOverride,
  ClientStatus,
  LayoutMode,
  CustomPartitionSpec,
  MulticastProbeReport,
  MulticastProbeStatus,
  ServerSnapshot,
  StartCaptureRequest,
} from "@/types/api";

interface PXEQueueTabProps {
  snapshot: ServerSnapshot;
  selectedDisks: Record<string, string>;
  probingMulticast?: boolean;
  togglingMulticast?: boolean;
  onToggleMulticast?: (enabled: boolean) => void;
  onSelectDisk: (clientId: string, diskPath: string) => void;
  onApproveClient: (
    client: ClientStatus,
    opts?: { force_unicast?: boolean; allow_removable_disk?: boolean }
  ) => void;
  onSetClientLayout?: (client: ClientStatus, override: ClientLayoutOverride | null) => Promise<void> | void;
  onStartCapture?: (client: ClientStatus, req: StartCaptureRequest) => void;
  onAutoShareCapturesSMB?: () => void;
  onApproveAll: () => void;
  onClientAction: (client: ClientStatus, action: PXEClientAction) => void;
  onInspectHardware: (client: ClientStatus) => void;
  onOpenLogs: (client: ClientStatus) => void;
  onMulticastAction: (
    endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe",
    label: string
  ) => void;
  onProbeAllNetwork?: () => void;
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

function formatLayoutOverrideBadge(ov?: ClientLayoutOverride): string {
  if (!ov) return "";
  if (ov.layout_mode === "full_c") return "Chia riêng: Full C:";
  if (ov.layout_mode === "split_cd") return `Chia riêng: C: ${ov.c_size_gb || 100} GB + D:`;
  const count = ov.custom_partitions?.length || 0;
  return `Chia riêng: Tùy chỉnh (${count} ổ)`;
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
  togglingMulticast = false,
  onToggleMulticast,
  onSelectDisk,
  onApproveClient,
  onSetClientLayout,
  onStartCapture,
  onAutoShareCapturesSMB,
  onApproveAll,
  onClientAction,
  onInspectHardware,
  onOpenLogs,
  onMulticastAction,
  onProbeAllNetwork,
}: PXEQueueTabProps) {
  const [allowUSBByClient, setAllowUSBByClient] = useState<Record<string, boolean>>({});
  const clients = snapshot.clients ?? [];
  const [captureClient, setCaptureClient] = useState<ClientStatus | null>(null);
  const [captureEngine, setCaptureEngine] = useState<"wimlib" | "terabyte" | "partclone">("wimlib");
  const [captureOutput, setCaptureOutput] = useState("windows-golden.wim");
  const terabyteAvailable = (snapshot.plugins ?? []).some(
    (p) => p.engine === "terabyte" && p.available
  );
  const [captureCompression, setCaptureCompression] = useState<"lzx" | "xpress" | "lzms">("lzx");
  const [captureSourcePart, setCaptureSourcePart] = useState("");
  const [captureManualPart, setCaptureManualPart] = useState(false);
  const [capturePostAction, setCapturePostAction] = useState<"shutdown" | "reboot" | "idle">("shutdown");
  const [tbiPickerClient, setTbiPickerClient] = useState<ClientStatus | null>(null);
  const [tbiSubmitting, setTbiSubmitting] = useState(false);
  const [layoutClient, setLayoutClient] = useState<ClientStatus | null>(null);
  const [layoutMode, setLayoutMode] = useState<"default" | LayoutMode>("default");
  const [layoutCSizeGB, setLayoutCSizeGB] = useState<number>(60);
  const [layoutCustomParts, setLayoutCustomParts] = useState<CustomPartitionSpec[]>([
    { label: "Windows", size_gb: 60, fill_remaining: false },
    { label: "Data", size_gb: 0, fill_remaining: true },
  ]);
  const [layoutSaving, setLayoutSaving] = useState(false);

  const openLayoutDialog = (c: ClientStatus) => {
    setLayoutClient(c);
    if (c.layout_override) {
      setLayoutMode(c.layout_override.layout_mode ?? "split_cd");
      setLayoutCSizeGB(c.layout_override.c_size_gb || 60);
      setLayoutCustomParts(
        c.layout_override.custom_partitions && c.layout_override.custom_partitions.length > 0
          ? c.layout_override.custom_partitions.map((p) => ({ ...p }))
          : [
              { label: "Windows", size_gb: 60, fill_remaining: false },
              { label: "Data", size_gb: 0, fill_remaining: true },
            ]
      );
    } else {
      const disks = c.registration.disks ?? [];
      const curPath = selectedDisks[c.id] || c.target_disk || disks[0]?.path || "";
      const diskInfo = disks.find((d) => d.path === curPath);
      const diskGiB = diskInfo ? Math.floor(diskInfo.size_bytes / (1024 * 1024 * 1024)) : 0;
      const suggestedC = diskGiB > 0 && diskGiB <= 140 ? Math.max(40, Math.floor(diskGiB * 0.6)) : Math.min(snapshot.config.c_size_gb || 100, 100);
      setLayoutMode(diskGiB > 0 && diskGiB < (snapshot.config.c_size_gb || 100) ? "full_c" : "split_cd");
      setLayoutCSizeGB(suggestedC);
      setLayoutCustomParts([
        { label: "Windows", size_gb: suggestedC, fill_remaining: false },
        { label: "Data", size_gb: 0, fill_remaining: true },
      ]);
    }
  };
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
            <CardTitle className="flex flex-wrap items-center gap-2 text-base">
              <span>
                Hàng đợi máy trạm PXE ({snapshot.active_slots}/{snapshot.max_slots} luồng đang chạy)
              </span>
              {snapshot.config.multicast_enabled ? (
                <Badge variant="default" className="text-[11px]">
                  <Radio className="mr-1 size-3" />
                  Multicast (1 luồng)
                </Badge>
              ) : (
                <Badge variant="secondary" className="text-[11px]">
                  Unicast (tối đa {snapshot.max_slots} luồng)
                </Badge>
              )}
            </CardTitle>
            <CardDescription>
              Ảnh đang chọn:{" "}
              <strong className="text-foreground">{snapshot.config.image_name || "Chưa chọn"}</strong>{" "}
              · Phân vùng: <code>{snapshot.config.layout_mode}</code> · Post-Install:{" "}
              {snapshot.config.post_install?.enabled ? "Bật" : "Tắt"}
            </CardDescription>
          </div>
          <div className="flex flex-wrap gap-2">
            {onToggleMulticast && (
              <Button
                size="sm"
                variant={snapshot.config.multicast_enabled ? "secondary" : "outline"}
                disabled={togglingMulticast || (!snapshot.config.multicast_enabled && !mc.available)}
                title={
                  !snapshot.config.multicast_enabled && !mc.available
                    ? mc.notes || "Multicast chưa sẵn sàng trên máy chủ này"
                    : snapshot.config.multicast_enabled
                      ? "Chuyển về chế độ Unicast"
                      : "Chuyển sang chế độ phát sóng Multicast (1 luồng cho cả phòng)"
                }
                onClick={() => onToggleMulticast(!snapshot.config.multicast_enabled)}
              >
                {togglingMulticast ? (
                  <Loader2 className="mr-1.5 size-3.5 animate-spin" />
                ) : (
                  <Radio className="mr-1.5 size-3.5" />
                )}
                {snapshot.config.multicast_enabled ? "Chuyển Unicast" : "Chuyển Multicast"}
              </Button>
            )}
            {onProbeAllNetwork && (
              <Button
                size="sm"
                variant="outline"
                disabled={clients.length === 0}
                onClick={onProbeAllNetwork}
                title="Đo băng thông & độ trễ mạng Unicast tới tất cả máy trạm đang trực tuyến"
              >
                <Activity className="mr-1.5 size-3.5" />
                Đo mạng phòng
              </Button>
            )}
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
                    const isCapture = c.registration.mode === "capture";
                    const baseMeta = CLIENT_STATE_LABELS[c.state] ?? {
                      label: c.state,
                      variant: "outline" as const,
                    };
                    const stMeta =
                      isCapture && c.state === "deploying"
                        ? { label: "Đang capture ảnh", variant: baseMeta.variant }
                        : baseMeta;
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
                            {isCapture && (
                              <Badge variant="secondary" className="border-amber-500/40 bg-amber-500/15 text-[10px] text-amber-600 dark:text-amber-400">
                                Capture Mode
                              </Badge>
                            )}
                            {c.short_code && (
                              <Badge variant="secondary" className="font-mono text-[10px]">
                                #{c.short_code}
                              </Badge>
                            )}
                            {c.layout_override && (
                              <Badge variant="secondary" className="border-sky-500/40 bg-sky-500/15 text-[10px] text-sky-600 dark:text-sky-400">
                                {formatLayoutOverrideBadge(c.layout_override)}
                              </Badge>
                            )}
                            {c.force_unicast && (
                              <Badge variant="outline" className="border-violet-500/40 text-[10px] text-violet-500">
                                Tách Unicast
                              </Badge>
                            )}
                            {c.multicast_kicked && (
                              <Badge variant="destructive" className="text-[10px]">
                                Bị tách Multicast
                              </Badge>
                            )}
                          </div>
                          <div className="font-mono text-xs text-muted-foreground">
                            {c.registration.ip} · {c.registration.mac}
                            {c.machine_label && c.machine_label !== c.display_name ? ` · ${c.machine_label}` : ""}
                          </div>
                        </td>
                        <td className="py-2.5 pr-3">
                          {isCapture ? (
                            <span className="font-mono text-xs text-muted-foreground">
                              {c.capture_output_name ? `→ ${c.capture_output_name}` : "Tự tìm phân vùng Windows"}
                            </span>
                          ) : ["pending_approval", "failed", "rejected"].includes(c.state) && disks.length > 0 ? (
                            (() => {
                              const curDiskInfo = disks.find((d) => d.path === curDisk);
                              const curDiskLabel = curDiskInfo
                                ? `${curDiskInfo.path} · ${formatBytes(curDiskInfo.size_bytes)} (${curDiskInfo.model || curDiskInfo.transport})${curDiskInfo.removable ? " [USB]" : ""}`
                                : curDisk || "--";
                              return (
                                <>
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
                                {curDiskInfo?.removable && (
                                  <label className="mt-1.5 flex items-center gap-1.5 text-[11px] text-amber-600 dark:text-amber-400">
                                    <Checkbox
                                      checked={Boolean(allowUSBByClient[c.id])}
                                      onCheckedChange={(v) =>
                                        setAllowUSBByClient((prev) => ({ ...prev, [c.id]: Boolean(v) }))
                                      }
                                    />
                                    Cho phép bung lên ổ USB
                                  </label>
                                )}
                              </>
                              );
                            })()
                          ) : (
                            <span className="font-mono text-xs">{c.target_disk || "--"}</span>
                          )}
                        </td>
                        <td className="py-2.5 pr-3">
                          <div className="flex flex-wrap items-center gap-2">
                            <Badge variant={stMeta.variant}>{stMeta.label}</Badge>
                            {c.state === "queued" && (c.queue_position ?? 0) > 0 && (
                              <Badge variant="outline" className="font-mono text-[10px]">
                                #{c.queue_position}
                              </Badge>
                            )}
                            {c.speed_mbps > 0 && (
                              <span className="font-mono text-xs text-muted-foreground">
                                {c.speed_mbps.toFixed(1)} MB/s
                              </span>
                            )}
                            {c.network_probe && (c.network_probe.throughput_mbps ?? 0) > 0 && (
                              <span className="font-mono text-[11px] text-muted-foreground">
                                Mạng: {c.network_probe.throughput_mbps?.toFixed(1)} MB/s
                                {c.network_probe.rtt_ms != null ? ` (${c.network_probe.rtt_ms.toFixed(1)} ms)` : ""}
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
                          {c.network_warnings && c.network_warnings.length > 0 && (
                            <div className="mt-0.5 text-xs text-amber-500">
                              Mạng: {c.network_warnings.join(" · ")}
                            </div>
                          )}
                          {c.bottleneck && (
                            <div className="mt-0.5 text-xs text-amber-600 dark:text-amber-400">
                              Nghẽn: {c.bottleneck}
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
                          <div className="inline-flex items-center justify-end gap-1.5">
                            {c.tbi_partitions && c.tbi_partitions.length > 1 && (
                              <Button
                                size="sm"
                                variant="default"
                                onClick={() => setTbiPickerClient(c)}
                              >
                                Chọn phân vùng ({c.tbi_partitions.length})
                              </Button>
                            )}
                            {["pending_approval", "failed", "rejected"].includes(c.state) && isCapture && (
                              <Button
                                size="sm"
                                onClick={() => {
                                  const scanned = c.registration.capture_partitions ?? [];
                                  const cleanWin = scanned.find((p) => p.has_kernel && !p.hibernated && !p.bitlocker);
                                  const fallback = scanned.find((p) => p.has_kernel) ?? scanned[0];
                                  setCaptureEngine("wimlib");
                                  setCaptureOutput(c.capture_output_name || "windows-golden.wim");
                                  setCaptureSourcePart(cleanWin?.path ?? fallback?.path ?? "");
                                  setCaptureManualPart(scanned.length === 0);
                                  setCaptureClient(c);
                                }}
                              >
                                <HardDriveDownload className="mr-1 size-3.5" />
                                Capture Image
                              </Button>
                            )}
                            {["pending_approval", "failed", "rejected"].includes(c.state) && !isCapture && (
                              <Button
                                size="sm"
                                onClick={() =>
                                  onApproveClient(c, {
                                    allow_removable_disk: Boolean(allowUSBByClient[c.id]),
                                  })
                                }
                              >
                                {c.state === "pending_approval" ? "Duyệt" : "Duyệt lại"}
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
                            <DropdownMenu>
                              <DropdownMenuTrigger
                                render={
                                  <Button
                                    size="icon-sm"
                                    variant="outline"
                                    aria-label={`Thao tác thêm cho ${c.display_name || c.id}`}
                                    title="Thao tác thêm"
                                  />
                                }
                              >
                                <MoreHorizontal className="size-4" />
                              </DropdownMenuTrigger>
                              <DropdownMenuContent align="end">
                                {["pending_approval", "failed", "rejected"].includes(c.state) && !isCapture && (
                                  <DropdownMenuItem onClick={() => openLayoutDialog(c)}>
                                    <SlidersHorizontal />
                                    Chia ổ riêng{c.layout_override ? " (đang bật)" : ""}
                                  </DropdownMenuItem>
                                )}
                                {["pending_approval", "failed", "rejected"].includes(c.state) &&
                                  !isCapture &&
                                  snapshot.config.multicast_enabled && (
                                    <DropdownMenuItem
                                      onClick={() =>
                                        onApproveClient(c, {
                                          force_unicast: true,
                                          allow_removable_disk: Boolean(allowUSBByClient[c.id]),
                                        })
                                      }
                                    >
                                      <Split />
                                      Tách Unicast
                                    </DropdownMenuItem>
                                  )}
                                {c.state === "deploying" && mc.active && !c.force_unicast && (
                                  <DropdownMenuItem
                                    onClick={() => onClientAction(c, "multicast-kick")}
                                  >
                                    <Split />
                                    Tách đợt Multicast
                                  </DropdownMenuItem>
                                )}
                                {c.state === "pending_approval" && (
                                  <DropdownMenuItem
                                    variant="destructive"
                                    onClick={() => onClientAction(c, "reject")}
                                  >
                                    <Ban />
                                    Từ chối
                                  </DropdownMenuItem>
                                )}
                                {(["pending_approval", "failed", "rejected"].includes(c.state) ||
                                  (c.state === "deploying" && mc.active && !c.force_unicast)) && (
                                  <DropdownMenuSeparator />
                                )}
                                <DropdownMenuItem onClick={() => onInspectHardware(c)}>
                                  <Cpu />
                                  Xem phần cứng
                                </DropdownMenuItem>
                                {c.has_postinstall_log && (
                                  <DropdownMenuItem onClick={() => onOpenLogs(c)}>
                                    <FileText />
                                    Xem Log Post-Install
                                  </DropdownMenuItem>
                                )}
                                {["pending_approval", "queued", "failed"].includes(c.state) && (
                                  <>
                                    <DropdownMenuSeparator />
                                    <DropdownMenuItem onClick={() => onClientAction(c, "reboot")}>
                                      <RotateCw />
                                      Khởi động lại
                                    </DropdownMenuItem>
                                    <DropdownMenuItem
                                      variant="destructive"
                                      onClick={() => onClientAction(c, "shutdown")}
                                    >
                                      <Power />
                                      Tắt nguồn
                                    </DropdownMenuItem>
                                  </>
                                )}
                              </DropdownMenuContent>
                            </DropdownMenu>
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

      <Dialog open={captureClient !== null} onOpenChange={(open) => { if (!open) setCaptureClient(null); }}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Capture Windows thành file ảnh</DialogTitle>
            <DialogDescription>
              Máy trạm {captureClient?.display_name || captureClient?.id} đang ở chế độ bảo vệ Capture (lan_mode=capture). File ảnh sẽ được ghi vào share captures/ rồi tự động chuyển sang images/.
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3 py-2">
            <div className="space-y-1">
              <Label>Engine capture</Label>
              <Select
                value={captureEngine}
                onValueChange={(v) => {
                  if (v !== "wimlib" && v !== "terabyte" && v !== "partclone") return;
                  setCaptureEngine(v);
                  setCaptureOutput((prev) => {
                    const base = prev.trim().replace(/\.(img\.zst|partclone|wim|esd|tbi)$/i, "") || "windows-golden";
                    const ext = v === "terabyte" ? "tbi" : v === "partclone" ? "img.zst" : "wim";
                    return `${base}.${ext}`;
                  });
                }}
              >
                <SelectTrigger size="sm">
                  <SelectValue>
                    {captureEngine === "terabyte"
                      ? "TeraByte imagel (.tbi)"
                      : captureEngine === "partclone"
                        ? "Partclone (.img.zst · Stream nhanh)"
                        : "wimlib-imagex (.wim / .esd)"}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="wimlib">wimlib-imagex (.wim / .esd)</SelectItem>
                  <SelectItem value="partclone">Partclone (.img.zst · Stream nhanh)</SelectItem>
                  {terabyteAvailable && (
                    <SelectItem value="terabyte">TeraByte imagel (.tbi)</SelectItem>
                  )}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label htmlFor="capture-output">
                {captureEngine === "terabyte"
                  ? "Tên file đầu ra (.tbi)"
                  : captureEngine === "partclone"
                    ? "Tên file đầu ra (.img.zst / .partclone)"
                    : "Tên file đầu ra (.wim / .esd)"}
              </Label>
              <Input
                id="capture-output"
                value={captureOutput}
                onChange={(e) => setCaptureOutput(e.target.value)}
                placeholder={
                  captureEngine === "terabyte"
                    ? "win11-golden.tbi"
                    : captureEngine === "partclone"
                      ? "win11-golden.img.zst"
                      : "win11-golden.wim"
                }
              />
            </div>
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1">
                <Label>Mức nén</Label>
                {captureEngine === "terabyte" ? (
                  <div className="flex h-8 items-center rounded-md border border-border bg-muted/40 px-2.5 text-xs text-muted-foreground">
                    TeraByte chuẩn (--comp:1)
                  </div>
                ) : (
                  <Select value={captureCompression} onValueChange={(v) => { if (v === "lzx" || v === "xpress" || v === "lzms") setCaptureCompression(v); }}>
                    <SelectTrigger size="sm">
                      <SelectValue>
                        {captureEngine === "partclone"
                          ? (captureCompression === "lzx" ? "Zstd -3 (Chuẩn · Khuyên dùng)" : captureCompression === "xpress" ? "Zstd -1 (Nhanh)" : "Zstd -9 (Nhỏ nhất · Chậm)")
                          : (captureCompression === "lzx" ? "LZX (Chuẩn · Khuyên dùng)" : captureCompression === "xpress" ? "XPRESS (Nhanh)" : "LZMS (Nhỏ nhất · Chậm)")}
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="lzx">LZX (Chuẩn · Khuyên dùng)</SelectItem>
                      <SelectItem value="xpress">XPRESS (Nhanh)</SelectItem>
                      <SelectItem value="lzms">LZMS (Nhỏ nhất · Chậm)</SelectItem>
                    </SelectContent>
                  </Select>
                )}
              </div>
              <div className="space-y-1">
                <Label>Sau khi capture</Label>
                <Select value={capturePostAction} onValueChange={(v) => { if (v === "shutdown" || v === "reboot" || v === "idle") setCapturePostAction(v); }}>
                  <SelectTrigger size="sm">
                    <SelectValue>
                      {capturePostAction === "shutdown" ? "Tắt máy" : capturePostAction === "reboot" ? "Khởi động lại" : "Giữ nguyên"}
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="shutdown">Tắt máy</SelectItem>
                    <SelectItem value="reboot">Khởi động lại</SelectItem>
                    <SelectItem value="idle">Giữ nguyên</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="capture-part">Phân vùng Windows nguồn</Label>
              {(() => {
                const scanned = captureClient?.registration.capture_partitions ?? [];
                const disks = captureEngine === "terabyte" ? (captureClient?.registration.disks ?? []) : [];
                const formatPart = (p: (typeof scanned)[number]) => {
                  const status = p.bitlocker
                    ? "BitLocker"
                    : p.hibernated
                      ? "Hibernated"
                      : p.has_kernel
                        ? "Windows"
                        : (p.fs_type || "NTFS").toUpperCase();
                  return [p.path, p.label, p.size, `[${status}]`].filter(Boolean).join(" · ");
                };
                if (scanned.length === 0 && disks.length === 0) {
                  return (
                    <>
                      <Input
                        id="capture-part"
                        value={captureSourcePart}
                        onChange={(e) => setCaptureSourcePart(e.target.value)}
                        placeholder="Để trống để tự tìm phân vùng Windows (vd: /dev/sda3)"
                      />
                      <p className="text-[11px] text-muted-foreground">
                        Chưa tự phát hiện được phân vùng Windows khi đăng ký. Có thể để trống để quét lại hoặc nhập tay.
                      </p>
                    </>
                  );
                }
                const selectedValue = captureManualPart ? "__manual__" : captureSourcePart;
                const selectedObj = scanned.find((p) => p.path === captureSourcePart);
                const selectedDisk = disks.find((d) => d.path === captureSourcePart);
                return (
                  <div className="space-y-2">
                    <Select
                      value={selectedValue}
                      onValueChange={(v) => {
                        if (v === "__manual__") {
                          setCaptureManualPart(true);
                          setCaptureSourcePart("");
                        } else if (v) {
                          setCaptureManualPart(false);
                          setCaptureSourcePart(v);
                        }
                      }}
                    >
                      <SelectTrigger size="sm" id="capture-part">
                        <SelectValue>
                          {captureManualPart
                            ? "Nhập tay đường dẫn phân vùng..."
                            : selectedDisk
                              ? `Toàn bộ ổ đĩa ${selectedDisk.path} (tất cả phân vùng)`
                              : selectedObj
                                ? formatPart(selectedObj)
                                : "Chọn phân vùng nguồn"}
                        </SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        {disks.map((d) => (
                          <SelectItem key={`disk-${d.path}`} value={d.path}>
                            {`Toàn bộ ổ đĩa ${d.path} (${formatBytes(d.size_bytes)} · tất cả phân vùng)`}
                          </SelectItem>
                        ))}
                        {scanned.map((p) => (
                          <SelectItem key={p.path} value={p.path}>
                            {formatPart(p)}
                          </SelectItem>
                        ))}
                        <SelectItem value="__manual__">Nhập tay đường dẫn phân vùng...</SelectItem>
                      </SelectContent>
                    </Select>
                    {captureManualPart && (
                      <Input
                        value={captureSourcePart}
                        onChange={(e) => setCaptureSourcePart(e.target.value)}
                        placeholder="vd: /dev/sda3 hoặc /dev/nvme0n1p3"
                      />
                    )}
                  </div>
                );
              })()}
            </div>
            {onAutoShareCapturesSMB && !snapshot.smb_detection?.captures_detected_url && (
              <div className="flex items-center justify-between rounded-md border border-border bg-muted/40 px-3 py-2 text-xs">
                <span className="text-muted-foreground">Cần SMB share ghi <code>captures/</code> trên server</span>
                <Button size="sm" variant="outline" onClick={onAutoShareCapturesSMB}>
                  Tạo share captures/
                </Button>
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setCaptureClient(null)}>Hủy</Button>
            <Button
              disabled={!captureOutput.trim() || !captureClient || !onStartCapture}
              onClick={() => {
                if (!captureClient || !onStartCapture) return;
                onStartCapture(captureClient, {
                  output_name: captureOutput.trim(),
                  engine: captureEngine,
                  compression: captureEngine === "terabyte" ? undefined : captureCompression,
                  source_partition: captureSourcePart.trim() || undefined,
                  post_action: capturePostAction,
                });
                setCaptureClient(null);
              }}
            >
              Bắt đầu Capture
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={Boolean(tbiPickerClient)} onOpenChange={(open) => { if (!open) setTbiPickerClient(null); }}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>Chọn phân vùng trong file .tbi</DialogTitle>
            <DialogDescription>
              Máy trạm {tbiPickerClient?.display_name || tbiPickerClient?.id} phát hiện{" "}
              {tbiPickerClient?.tbi_partitions?.length ?? 0} phân vùng trong file ảnh .tbi. Chọn một phân vùng cụ thể hoặc restore tất cả.
            </DialogDescription>
          </DialogHeader>
          <div className="max-h-72 space-y-2 overflow-y-auto py-2">
            {(tbiPickerClient?.tbi_partitions ?? []).map((p) => (
              <Button
                key={p.id}
                variant="outline"
                className="h-auto w-full justify-start py-2 text-left font-mono text-xs"
                disabled={tbiSubmitting || !tbiPickerClient}
                onClick={async () => {
                  if (!tbiPickerClient) return;
                  setTbiSubmitting(true);
                  try {
                    await apiRequest(`/api/clients/${encodeURIComponent(tbiPickerClient.id)}/select-tbi-partition`, {
                      method: "POST",
                      body: JSON.stringify({ part_id: p.id }),
                    });
                    setTbiPickerClient(null);
                  } finally {
                    setTbiSubmitting(false);
                  }
                }}
              >
                <span className="mr-2 font-semibold text-primary">{p.id}</span>
                <span className="truncate text-muted-foreground">{p.label || p.raw_line || ""}</span>
              </Button>
            ))}
          </div>
          <DialogFooter className="flex-row justify-between sm:justify-between">
            <Button variant="outline" disabled={tbiSubmitting} onClick={() => setTbiPickerClient(null)}>
              Đóng
            </Button>
            <Button
              disabled={tbiSubmitting || !tbiPickerClient}
              onClick={async () => {
                if (!tbiPickerClient) return;
                setTbiSubmitting(true);
                try {
                  await apiRequest(`/api/clients/${encodeURIComponent(tbiPickerClient.id)}/select-tbi-partition`, {
                    method: "POST",
                    body: JSON.stringify({ part_id: "all" }),
                  });
                  setTbiPickerClient(null);
                } finally {
                  setTbiSubmitting(false);
                }
              }}
            >
              Chọn tất cả (toàn bộ ảnh)
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={Boolean(layoutClient)} onOpenChange={(open) => !open && setLayoutClient(null)}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>
              Chia ổ riêng — {layoutClient?.display_name || layoutClient?.assigned_hostname || layoutClient?.id}
            </DialogTitle>
            <DialogDescription>
              Ghi đè cấu hình phân vùng riêng cho máy này (không ảnh hưởng cấu hình chung{" "}
              <code>{snapshot.config.layout_mode}</code>
              {snapshot.config.layout_mode === "split_cd" ? ` · C: ${snapshot.config.c_size_gb} GB` : ""}).
              {(() => {
                if (!layoutClient) return null;
                const ds = layoutClient.registration.disks ?? [];
                const p = selectedDisks[layoutClient.id] || layoutClient.target_disk || ds[0]?.path || "";
                const info = ds.find((d) => d.path === p);
                return info ? ` Ổ đang chọn: ${info.path} (${formatBytes(info.size_bytes)}).` : null;
              })()}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-4">
            <div className="space-y-1.5">
              <Label>Kiểu chia ổ cho máy này</Label>
              <Select
                value={layoutMode}
                onValueChange={(v) => {
                  if (v) setLayoutMode(v as "default" | LayoutMode);
                }}
              >
                <SelectTrigger>
                  <SelectValue>
                    {layoutMode === "default"
                      ? "Dùng theo cấu hình chung"
                      : layoutMode === "full_c"
                        ? "Gộp 1 ổ C: duy nhất (Full C:)"
                        : layoutMode === "split_cd"
                          ? "Chia 2 ổ C: + D: (tùy chỉnh dung lượng C:)"
                          : "Tùy chỉnh nhiều phân vùng (1–4 ổ)"}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="default">Dùng theo cấu hình chung</SelectItem>
                  <SelectItem value="full_c">Gộp 1 ổ C: duy nhất (Full C:)</SelectItem>
                  <SelectItem value="split_cd">Chia 2 ổ C: + D: (tùy chỉnh dung lượng C:)</SelectItem>
                  <SelectItem value="custom">Tùy chỉnh nhiều phân vùng (1–4 ổ)</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {layoutMode === "split_cd" && (
              <div className="space-y-1.5">
                <Label htmlFor="client-override-c-size">Dung lượng ổ C: riêng (GB)</Label>
                <Input
                  id="client-override-c-size"
                  type="number"
                  min={20}
                  max={4000}
                  value={layoutCSizeGB}
                  onChange={(e) => setLayoutCSizeGB(parseInt(e.target.value, 10) || 60)}
                />
              </div>
            )}

            {layoutMode === "custom" && (
              <div className="space-y-2.5 border-t border-border pt-3">
                <div className="flex items-center justify-between">
                  <span className="text-xs font-medium text-muted-foreground">
                    Phân vùng tùy chỉnh (tối đa 4 ổ: C:, D:, E:, F:)
                  </span>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={layoutCustomParts.length >= 4}
                    onClick={() =>
                      setLayoutCustomParts((prev) => [
                        ...prev,
                        { label: `Data${prev.length}`, size_gb: 30, fill_remaining: false },
                      ])
                    }
                  >
                    <Plus className="mr-1 size-3.5" />
                    Thêm ổ
                  </Button>
                </div>
                {layoutCustomParts.map((part, idx) => {
                  const letter = ["C", "D", "E", "F"][idx] || "?";
                  return (
                    <div key={idx} className="grid grid-cols-12 items-center gap-2">
                      <span className="col-span-1 font-mono text-xs font-semibold">{letter}:</span>
                      <Input
                        className="col-span-4 h-8 text-xs"
                        value={part.label}
                        placeholder="Nhãn ổ"
                        onChange={(e) =>
                          setLayoutCustomParts((prev) =>
                            prev.map((item, i) => (i === idx ? { ...item, label: e.target.value } : item))
                          )
                        }
                      />
                      <Input
                        className="col-span-3 h-8 text-xs"
                        type="number"
                        min={1}
                        disabled={part.fill_remaining}
                        value={part.fill_remaining ? "" : part.size_gb}
                        placeholder={part.fill_remaining ? "Phần còn lại" : "GB"}
                        onChange={(e) =>
                          setLayoutCustomParts((prev) =>
                            prev.map((item, i) =>
                              i === idx ? { ...item, size_gb: parseInt(e.target.value, 10) || 0 } : item
                            )
                          )
                        }
                      />
                      <label className="col-span-3 flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <Checkbox
                          checked={part.fill_remaining}
                          onCheckedChange={(v) =>
                            setLayoutCustomParts((prev) =>
                              prev.map((item, i) =>
                                i === idx
                                  ? { ...item, fill_remaining: Boolean(v), size_gb: Boolean(v) ? 0 : item.size_gb || 30 }
                                  : Boolean(v)
                                    ? { ...item, fill_remaining: false }
                                    : item
                              )
                            )
                          }
                        />
                        Còn lại
                      </label>
                      <div className="col-span-1 flex justify-end">
                        {idx > 0 && (
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            onClick={() =>
                              setLayoutCustomParts((prev) => prev.filter((_, i) => i !== idx))
                            }
                          >
                            <Trash2 className="size-3.5 text-destructive" />
                          </Button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" disabled={layoutSaving} onClick={() => setLayoutClient(null)}>
              Hủy
            </Button>
            <Button
              disabled={layoutSaving || !layoutClient}
              onClick={async () => {
                if (!layoutClient) return;
                setLayoutSaving(true);
                try {
                  const payload: ClientLayoutOverride | null =
                    layoutMode === "default"
                      ? null
                      : layoutMode === "full_c"
                        ? { layout_mode: "full_c" }
                        : layoutMode === "split_cd"
                          ? { layout_mode: "split_cd", c_size_gb: layoutCSizeGB }
                          : { layout_mode: "custom", custom_partitions: layoutCustomParts };
                  if (onSetClientLayout) {
                    await onSetClientLayout(layoutClient, payload);
                  } else {
                    await apiRequest(`/api/clients/${encodeURIComponent(layoutClient.id)}/layout`, {
                      method: "POST",
                      body: JSON.stringify({ layout_override: payload }),
                    });
                  }
                  setLayoutClient(null);
                } finally {
                  setLayoutSaving(false);
                }
              }}
            >
              {layoutSaving ? "Đang lưu..." : "Lưu chia ổ riêng"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}

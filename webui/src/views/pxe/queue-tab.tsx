import { useState } from "react";
import { Activity, Ban, CheckCircle2, Cpu, FileText, HardDriveDownload, Loader2, MoreHorizontal, Power, Radio, RotateCw, SlidersHorizontal, Split, XCircle } from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Checkbox,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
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
  ClientLayoutOverride,
  ClientStatus,
  ServerSnapshot,
  StartCaptureRequest,
} from "@/types/api";
import { CaptureDialog } from "./capture-dialog";
import { LayoutOverrideDialog } from "./layout-override-dialog";
import { MulticastPanels } from "./multicast-panels";
import { TBIPickerDialog } from "./tbi-picker-dialog";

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

function formatLayoutOverrideBadge(ov?: ClientLayoutOverride): string {
  if (!ov) return "";
  if (ov.layout_mode === "full_c") return "Chia riêng: Full C:";
  if (ov.layout_mode === "split_cd") return `Chia riêng: C: ${ov.c_size_gb || 100} GB + D:`;
  const count = ov.custom_partitions?.length || 0;
  return `Chia riêng: Tùy chỉnh (${count} ổ)`;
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
  const [captureClient, setCaptureClient] = useState<ClientStatus | null>(null);
  const [tbiPickerClient, setTbiPickerClient] = useState<ClientStatus | null>(null);
  const [layoutClient, setLayoutClient] = useState<ClientStatus | null>(null);

  const clients = snapshot.clients ?? [];
  const terabyteAvailable = (snapshot.plugins ?? []).some(
    (p) => p.engine === "terabyte" && p.available
  );
  const mc = snapshot.multicast;
  const mcProbe = snapshot.network?.multicast_probe;
  const isProbing = probingMulticast || mcProbe?.status === "running";
  const pendingCount = clients.filter(
    (c) => c.state === "pending_approval" && c.registration.mode !== "capture"
  ).length;
  const openLayoutDialog = (c: ClientStatus) => setLayoutClient(c);

  return (
    <div className="space-y-4">
      <MulticastPanels
        snapshot={snapshot}
        onMulticastAction={onMulticastAction}
      />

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
                                onClick={() => setCaptureClient(c)}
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

      <CaptureDialog
        client={captureClient}
        snapshot={snapshot}
        terabyteAvailable={terabyteAvailable}
        onClose={() => setCaptureClient(null)}
        onStartCapture={onStartCapture}
        onAutoShareCapturesSMB={onAutoShareCapturesSMB}
      />

      <TBIPickerDialog
        client={tbiPickerClient}
        onClose={() => setTbiPickerClient(null)}
      />

      <LayoutOverrideDialog
        client={layoutClient}
        snapshot={snapshot}
        selectedDisks={selectedDisks}
        onClose={() => setLayoutClient(null)}
        onSetClientLayout={onSetClientLayout}
      />
    </div>
  );
}

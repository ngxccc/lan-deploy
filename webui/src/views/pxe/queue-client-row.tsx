import { memo } from "react";
import {
  Ban,
  Cpu,
  FileText,
  HardDriveDownload,
  MoreHorizontal,
  Power,
  RotateCw,
  SlidersHorizontal,
  Split,
  XCircle,
} from "lucide-react";
import {
  Badge,
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Progress,
  TableCell,
  TableRow,
} from "@/index";
import { CheckboxField } from "@/components/checkbox-field";
import { SelectField } from "@/components/select-field";
import { CLIENT_STATE_LABELS } from "@/lib/api";
import {
  canApproveClient,
  clientLabel,
  formatDiskLabel,
  formatLayoutOverrideBadge,
  isClientActive,
  isClientCancellable,
  resolveClientDisk,
} from "@/lib/pxe-utils";
import type { PXEClientAction } from "@/lib/server-client";
import type { ClientStatus } from "@/types/api";

interface QueueClientRowProps {
  client: ClientStatus;
  selectedDisks: Record<string, string>;
  allowUSB: boolean;
  multicastEnabled: boolean;
  multicastActive: boolean;
  onSelectDisk: (clientId: string, diskPath: string) => void;
  onAllowUSBChange: (clientId: string, allow: boolean) => void;
  onApproveClient: (
    client: ClientStatus,
    opts?: { force_unicast?: boolean; allow_removable_disk?: boolean }
  ) => void;
  onClientAction: (client: ClientStatus, action: PXEClientAction) => void;
  onInspectHardware: (client: ClientStatus) => void;
  onOpenLogs: (client: ClientStatus) => void;
  onOpenCapture: (client: ClientStatus) => void;
  onOpenTBIPicker: (client: ClientStatus) => void;
  onOpenLayoutDialog: (client: ClientStatus) => void;
}

export const QueueClientRow = memo(function QueueClientRow({
  client: c,
  selectedDisks,
  allowUSB,
  multicastEnabled,
  multicastActive,
  onSelectDisk,
  onAllowUSBChange,
  onApproveClient,
  onClientAction,
  onInspectHardware,
  onOpenLogs,
  onOpenCapture,
  onOpenTBIPicker,
  onOpenLayoutDialog,
}: QueueClientRowProps) {
  const isCapture = c.registration.mode === "capture";
  const approvable = canApproveClient(c);
  const active = isClientActive(c);
  const cancellable = isClientCancellable(c);
  const baseMeta = CLIENT_STATE_LABELS[c.state] ?? {
    label: c.state,
    variant: "outline" as const,
  };
  const stMeta =
    isCapture && c.state === "deploying"
      ? { label: "Đang capture ảnh", variant: baseMeta.variant }
      : baseMeta;

  const disks = c.registration.disks ?? [];
  const curDisk = resolveClientDisk(c, selectedDisks);
  const curDiskInfo = disks.find((d) => d.path === curDisk);
  const diskOptions = disks.map((d) => ({
    value: d.path,
    label: formatDiskLabel(d, { includeRemovableTag: true }),
  }));

  return (
    <TableRow>
      <TableCell>
        <div className="flex items-center gap-2">
          <span className="font-medium">{clientLabel(c, true)}</span>
          <Badge variant="outline" className="text-[10px]">
            {c.registration.firmware?.toUpperCase() || "PXE"}
          </Badge>
          {isCapture && (
            <Badge
              variant="secondary"
              className="border-[var(--status-warning)]/40 bg-[var(--status-warning)]/15 text-[10px] text-[var(--status-warning)]"
            >
              Capture Mode
            </Badge>
          )}
          {c.short_code && (
            <Badge variant="secondary" className="font-mono text-[10px]">
              #{c.short_code}
            </Badge>
          )}
          {c.layout_override && (
            <Badge
              variant="secondary"
              className="border-[var(--status-info)]/40 bg-[var(--status-info)]/15 text-[10px] text-[var(--status-info)]"
            >
              {formatLayoutOverrideBadge(c.layout_override)}
            </Badge>
          )}
          {c.force_unicast && (
            <Badge
              variant="outline"
              className="border-[var(--status-info)]/40 text-[10px] text-[var(--status-info)]"
            >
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
      </TableCell>

      <TableCell>
        {isCapture ? (
          <span className="font-mono text-xs text-muted-foreground">
            {c.capture_output_name ? `→ ${c.capture_output_name}` : "Tự tìm phân vùng Windows"}
          </span>
        ) : approvable && disks.length > 0 ? (
          <>
            <SelectField
              size="sm"
              value={curDisk}
              options={diskOptions}
              placeholder={curDisk || "--"}
              triggerClassName="max-w-[240px] text-xs"
              onValueChange={(v) => onSelectDisk(c.id, v)}
            />
            {curDiskInfo?.removable && (
              <CheckboxField
                checked={allowUSB}
                onCheckedChange={(v) => onAllowUSBChange(c.id, v)}
                className="mt-1.5 gap-1.5 text-[11px] text-[var(--status-warning)]"
                label="Cho phép bung lên ổ USB"
              />
            )}
          </>
        ) : (
          <span className="font-mono text-xs">{c.target_disk || "--"}</span>
        )}
      </TableCell>

      <TableCell>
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
              Mạng: {c.network_probe.throughput_mbps?.toFixed(1)} Mbps
              {c.network_probe.rtt_ms != null ? ` (${c.network_probe.rtt_ms.toFixed(1)} ms)` : ""}
            </span>
          )}
        </div>
        {active && (
          <div className="mt-1.5 flex items-center gap-2">
            <Progress value={Math.round(c.progress_percent || 0)} className="h-1.5 w-36" />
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
          <div className="mt-0.5 text-xs text-destructive">{c.capacity_error}</div>
        )}
        {c.warnings && c.warnings.length > 0 && (
          <div className="mt-0.5 text-xs text-[var(--status-warning)]">
            {c.warnings.join(" · ")}
          </div>
        )}
        {c.network_warnings && c.network_warnings.length > 0 && (
          <div className="mt-0.5 text-xs text-[var(--status-warning)]">
            Mạng: {c.network_warnings.join(" · ")}
          </div>
        )}
        {c.bottleneck && (
          <div className="mt-0.5 text-xs text-[var(--status-warning)]">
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
      </TableCell>

      <TableCell className="pr-0 text-right">
        <div className="inline-flex items-center justify-end gap-1.5">
          {c.tbi_partitions && c.tbi_partitions.length > 1 && (
            <Button size="sm" variant="default" onClick={() => onOpenTBIPicker(c)}>
              Chọn phân vùng ({c.tbi_partitions.length})
            </Button>
          )}
          {approvable && isCapture && (
            <Button size="sm" onClick={() => onOpenCapture(c)}>
              <HardDriveDownload className="mr-1 size-3.5" />
              Capture Image
            </Button>
          )}
          {approvable && !isCapture && (
            <Button
              size="sm"
              onClick={() => onApproveClient(c, { allow_removable_disk: allowUSB })}
            >
              {c.state === "pending_approval" ? "Duyệt" : "Duyệt lại"}
            </Button>
          )}
          {cancellable && (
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
                  aria-label={`Thao tác thêm cho ${clientLabel(c)}`}
                  title="Thao tác thêm"
                />
              }
            >
              <MoreHorizontal className="size-4" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {approvable && !isCapture && (
                <DropdownMenuItem onClick={() => onOpenLayoutDialog(c)}>
                  <SlidersHorizontal />
                  Chia ổ riêng{c.layout_override ? " (đang bật)" : ""}
                </DropdownMenuItem>
              )}
              {approvable && !isCapture && multicastEnabled && (
                <DropdownMenuItem
                  onClick={() =>
                    onApproveClient(c, {
                      force_unicast: true,
                      allow_removable_disk: allowUSB,
                    })
                  }
                >
                  <Split />
                  Tách Unicast
                </DropdownMenuItem>
              )}
              {c.state === "deploying" && multicastActive && !c.force_unicast && (
                <DropdownMenuItem onClick={() => onClientAction(c, "multicast-kick")}>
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
              {(approvable || (c.state === "deploying" && multicastActive && !c.force_unicast)) && (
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
      </TableCell>
    </TableRow>
  );
});

import { Loader2, Radio } from "lucide-react";
import {
  Alert,
  AlertDescription,
  Badge,
  Button,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/index";
import type { MulticastProbeReport, MulticastProbeStatus, ServerSnapshot } from "@/types/api";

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

interface MulticastPanelsProps {
  snapshot: ServerSnapshot;
  onMulticastAction: (
    endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe",
    label: string
  ) => void;
}

export function MulticastPanels({
  snapshot,
  onMulticastAction,
}: MulticastPanelsProps) {
  const mc = snapshot.multicast;
  const mcProbe = snapshot.network?.multicast_probe;
  const showProbeReport = hasProbeResult(mcProbe);
  const probeMeta = mcProbe
    ? (PROBE_STATUS_META[mcProbe.status] ?? { label: mcProbe.status, variant: "outline" as const })
    : null;

  return (
    <>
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
              <div className="border-t border-border pt-2">
                <Table className="text-xs">
                  <TableHeader className="border-0">
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="py-1">Máy trạm</TableHead>
                      <TableHead className="py-1">Link</TableHead>
                      <TableHead className="py-1">Gói nhận</TableHead>
                      <TableHead className="py-1">Mất gói</TableHead>
                      <TableHead className="py-1">Tốc độ</TableHead>
                      <TableHead className="py-1">RTT</TableHead>
                      <TableHead className="py-1 pr-0">Kết quả</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody className="divide-border/60">
                    {mcProbe.clients.map((pc) => {
                      const cMeta = pc.status
                        ? PROBE_STATUS_META[pc.status]
                        : { label: "Chờ", variant: "outline" as const };
                      return (
                        <TableRow key={pc.client_id} className="hover:bg-transparent">
                          <TableCell className="py-1.5 font-medium text-foreground">
                            {pc.display_name || pc.client_id}
                          </TableCell>
                          <TableCell className="py-1.5 font-mono text-muted-foreground">
                            {pc.link_speed_mbps ? `${pc.link_speed_mbps} Mbps` : "--"}
                          </TableCell>
                          <TableCell className="py-1.5 font-mono text-muted-foreground">
                            {pc.packets_sent
                              ? `${pc.packets_received ?? 0}/${pc.packets_sent}`
                              : "--"}
                          </TableCell>
                          <TableCell className="py-1.5 font-mono text-muted-foreground">
                            {pc.loss_percent.toFixed(1)}%
                          </TableCell>
                          <TableCell className="py-1.5 font-mono text-muted-foreground">
                            {pc.throughput_mbps ? `${pc.throughput_mbps.toFixed(1)} MB/s` : "--"}
                          </TableCell>
                          <TableCell className="py-1.5 font-mono text-muted-foreground">
                            {pc.rtt_ms ? `${pc.rtt_ms.toFixed(1)} ms` : "--"}
                          </TableCell>
                          <TableCell className="py-1.5 pr-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant={cMeta.variant} className="text-[10px]">
                                {cMeta.label}
                              </Badge>
                              {pc.error && (
                                <span className="text-destructive break-words">{pc.error}</span>
                              )}
                            </div>
                          </TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </div>
            )}
          </AlertDescription>
        </Alert>
      )}
    </>
  );
}

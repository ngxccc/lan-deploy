import { Activity, CheckCircle2, Loader2, Radio } from "lucide-react";
import { Badge, Button } from "@/index";
import { SectionCardHeader } from "@/components/section-card-header";
import type { ServerSnapshot } from "@/types/api";

interface QueueToolbarProps {
  snapshot: ServerSnapshot;
  clientCount: number;
  pendingCount: number;
  isProbing: boolean;
  togglingMulticast: boolean;
  onToggleMulticast?: (enabled: boolean) => void;
  onProbeAllNetwork?: () => void;
  onProbeMulticast: () => void;
  onApproveAll: () => void;
}

export function QueueToolbar({
  snapshot,
  clientCount,
  pendingCount,
  isProbing,
  togglingMulticast,
  onToggleMulticast,
  onProbeAllNetwork,
  onProbeMulticast,
  onApproveAll,
}: QueueToolbarProps) {
  const mc = snapshot.multicast;
  const multicastEnabled = snapshot.config.multicast_enabled;

  return (
    <SectionCardHeader
      titleClassName="flex flex-wrap items-center gap-2"
      title={
        <>
          <span>
            Hàng đợi máy trạm PXE ({snapshot.active_slots}/{snapshot.max_slots} luồng đang chạy)
          </span>
          {multicastEnabled ? (
            <Badge variant="default" className="text-[11px]">
              <Radio className="mr-1 size-3" />
              Multicast (1 luồng)
            </Badge>
          ) : (
            <Badge variant="secondary" className="text-[11px]">
              Unicast (tối đa {snapshot.max_slots} luồng)
            </Badge>
          )}
        </>
      }
      description={
        <>
          Ảnh đang chọn:{" "}
          <strong className="text-foreground">{snapshot.config.image_name || "Chưa chọn"}</strong>{" "}
          · Phân vùng: <code>{snapshot.config.layout_mode}</code> · Post-Install:{" "}
          {snapshot.config.post_install?.enabled ? "Bật" : "Tắt"}
        </>
      }
      actions={
        <>
          {onToggleMulticast && (
            <Button
              size="sm"
              variant={multicastEnabled ? "secondary" : "outline"}
              disabled={togglingMulticast || (!multicastEnabled && !mc.available)}
              title={
                !multicastEnabled && !mc.available
                  ? mc.notes || "Multicast chưa sẵn sàng trên máy chủ này"
                  : multicastEnabled
                    ? "Chuyển về chế độ Unicast"
                    : "Chuyển sang chế độ phát sóng Multicast (1 luồng cho cả phòng)"
              }
              onClick={() => onToggleMulticast(!multicastEnabled)}
            >
              {togglingMulticast ? (
                <Loader2 className="mr-1.5 size-3.5 animate-spin" />
              ) : (
                <Radio className="mr-1.5 size-3.5" />
              )}
              {multicastEnabled ? "Chuyển Unicast" : "Chuyển Multicast"}
            </Button>
          )}
          {onProbeAllNetwork && (
            <Button
              size="sm"
              variant="outline"
              disabled={clientCount === 0}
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
            onClick={onProbeMulticast}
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
        </>
      }
    />
  );
}

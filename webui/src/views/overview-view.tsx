import {
  ArrowRight,
  CheckCircle2,
  AlertTriangle,
  HardDrive,
  MonitorCheck,
  Network,
  RefreshCw,
  Snowflake,
  Server,
  Wrench,
} from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/index";
import type { ServerSnapshot } from "@/types/api";

export type NavSection = "overview" | "pxe" | "windows" | "system";

interface OverviewViewProps {
  snapshot: ServerSnapshot;
  onNavigate: (section: NavSection, subtab?: string) => void;
}

export function OverviewView({ snapshot, onNavigate }: OverviewViewProps) {
  const clients = snapshot.clients ?? [];
  const winAgents = snapshot.win_agents ?? [];
  const images = snapshot.images ?? [];
  const pendingPXE = clients.filter((c) => c.state === "pending").length;
  const activePXE = clients.filter((c) =>
    ["deploying", "postinstall", "queued", "multicast_waiting"].includes(c.state)
  ).length;
  const onlineWin = winAgents.filter((a) => a.state !== "offline").length;
  const frozenWin = winAgents.filter((a) => a.registration?.uwf_state === "enabled").length;
  const rtNet = snapshot.runtime_network;
  const pxeRunning = Boolean(snapshot.pxe_active);
  const updateAvail = Boolean(snapshot.server_update?.update_available);

  const checklist = [
    {
      label: "Mạng & Dịch vụ PXE",
      ok: pxeRunning,
      detail: pxeRunning
        ? `${snapshot.interface_name || "NIC"} · ${snapshot.server_ip}:${snapshot.http_port} (${snapshot.dhcp_mode === "standalone" ? "Standalone DHCP" : "ProxyDHCP"})`
        : rtNet?.pxe_error || rtNet?.standby_reason || "PXE chưa hoạt động",
      actionLabel: "Cấu hình mạng",
      onClick: () => onNavigate("system", "network"),
    },
    {
      label: "Ảnh hệ điều hành sẵn sàng",
      ok: Boolean(snapshot.config.image_name && images.some((i) => i.name === snapshot.config.image_name)),
      detail: snapshot.config.image_name
        ? `Đang chọn: ${snapshot.config.image_name} (${images.length} ảnh trong kho)`
        : `Chưa chọn file ảnh (${images.length} ảnh trong kho)`,
      actionLabel: "Chọn ảnh",
      onClick: () => onNavigate("pxe", "config"),
    },
    {
      label: "Tăng tốc mạng (SMB / Multicast)",
      ok: Boolean(snapshot.config.smb_share_url || snapshot.config.multicast_enabled),
      detail: snapshot.config.multicast_enabled
        ? `Multicast đang bật (tối thiểu ${snapshot.config.multicast_min_clients} máy)`
        : snapshot.config.smb_share_url
          ? `SMB: ${snapshot.config.smb_share_url}`
          : "Đang dùng HTTP đơn luồng (khuyên bật SMB hoặc Multicast khi bung nhiều máy)",
      actionLabel: "Thiết lập",
      onClick: () => onNavigate("pxe", "config"),
    },
    {
      label: "Tác vụ sau khi bung Win (Post-Install)",
      ok: Boolean(snapshot.config.post_install?.enabled),
      detail: snapshot.config.post_install?.enabled
        ? `Đã bật · ${snapshot.config.post_install.winget_packages?.length || 0} app, ${snapshot.config.post_install.builtin_tasks?.length || 0} tiện ích`
        : "Đang tắt (máy bung xong vào thẳng Windows không chạy thêm script)",
      actionLabel: "Tùy chỉnh",
      onClick: () => onNavigate("pxe", "postinstall"),
    },
  ];

  return (
    <div className="space-y-6">
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-2">
            <CardDescription>Máy trạm PXE</CardDescription>
            <HardDrive className="size-4 text-muted-foreground" />
          </CardHeader>
          <CardContent>
            <div className="text-2xl font-bold tabular-nums">{clients.length}</div>
            <p className="mt-1 text-xs text-muted-foreground">
              {pendingPXE} chờ duyệt · {activePXE} đang triển khai ({snapshot.active_slots}/{snapshot.max_slots} luồng)
            </p>
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-2">
            <CardDescription>Máy Windows Online</CardDescription>
            <MonitorCheck className="size-4 text-muted-foreground" />
          </CardHeader>
          <CardContent>
            <div className="text-2xl font-bold tabular-nums">{onlineWin}</div>
            <p className="mt-1 text-xs text-muted-foreground">
              {winAgents.length} tổng đăng ký · {frozenWin} đang đóng băng UWF
            </p>
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-2">
            <CardDescription>Trạng thái PXE &amp; Mạng</CardDescription>
            <Network className="size-4 text-muted-foreground" />
          </CardHeader>
          <CardContent>
            <div className="flex items-center gap-2">
              <Badge variant={pxeRunning ? "default" : "destructive"}>
                {pxeRunning ? "Đang chạy" : "Tạm dừng"}
              </Badge>
              <span className="font-mono text-xs text-muted-foreground">
                {snapshot.server_ip}:{snapshot.http_port}
              </span>
            </div>
            <p className="mt-1.5 text-xs text-muted-foreground">
              {snapshot.dhcp_mode === "standalone" ? "Standalone DHCP" : "ProxyDHCP"} · {snapshot.interface_name || "--"}
            </p>
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-2">
            <CardDescription>Phiên bản Server</CardDescription>
            <Server className="size-4 text-muted-foreground" />
          </CardHeader>
          <CardContent>
            <div className="flex items-center gap-2">
              <span className="font-mono text-lg font-semibold">
                {snapshot.server_update?.current_version || "dev"}
              </span>
              {updateAvail && (
                <Badge variant="default" className="text-[11px]">
                  Có bản mới
                </Badge>
              )}
            </div>
            <Button
              variant="link"
              className="mt-1 h-auto p-0 text-xs"
              onClick={() => onNavigate("system", "security")}
            >
              {updateAvail ? "Cập nhật ngay" : "Kiểm tra cập nhật"}
            </Button>
          </CardContent>
        </Card>
      </div>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <Card className="flex flex-col justify-between border-border/80">
          <CardHeader>
            <div className="flex items-center justify-between">
              <Badge variant="secondary">Luồng 1 · Cài mới qua mạng</Badge>
              <HardDrive className="size-5 text-muted-foreground" />
            </div>
            <CardTitle className="mt-2 text-lg">Bung ảnh PXE hàng loạt</CardTitle>
            <CardDescription>
              Chọn ảnh hệ điều hành, cấu hình chia ổ cứng &amp; Post-Install, sau đó duyệt máy trạm boot PXE để bung đồng loạt (HTTP / SMB / Multicast).
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap gap-2">
            <Button onClick={() => onNavigate("pxe", "queue")}>
              Mở Hàng đợi PXE
              <ArrowRight className="ml-1.5 size-4" />
            </Button>
            <Button variant="outline" onClick={() => onNavigate("pxe", "config")}>
              Cấu hình ảnh &amp; phân vùng
            </Button>
          </CardContent>
        </Card>

        <Card className="flex flex-col justify-between border-border/80">
          <CardHeader>
            <div className="flex items-center justify-between">
              <Badge variant="secondary">Luồng 2 · Vận hành hằng ngày</Badge>
              <Snowflake className="size-5 text-muted-foreground" />
            </div>
            <CardTitle className="mt-2 text-lg">Quản lý phòng máy Windows</CardTitle>
            <CardDescription>
              Quét LAN tìm máy lỗi firewall, cài đặt WinAgent, đẩy phần mềm/Office/30 tiện ích/driver từ xa và bật/tắt đóng băng ổ C: (UWF) 1-click.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap gap-2">
            <Button onClick={() => onNavigate("windows", "online")}>
              Mở Máy Windows Online
              <ArrowRight className="ml-1.5 size-4" />
            </Button>
            <Button variant="outline" onClick={() => onNavigate("windows", "lanscan")}>
              <Wrench className="mr-1.5 size-4" />
              Quét mạng LAN
            </Button>
          </CardContent>
        </Card>
      </div>

      <Card>
        <CardHeader className="flex flex-row items-center justify-between">
          <div>
            <CardTitle className="text-base">Checklist sẵn sàng trước khi triển khai</CardTitle>
            <CardDescription>
              Kiểm tra nhanh 4 hạng mục cốt lõi của máy chủ LAN Deploy.
            </CardDescription>
          </div>
          <Button variant="outline" size="sm" onClick={() => onNavigate("system", "logs")}>
            <RefreshCw className="mr-1.5 size-3.5" />
            Xem Console Server
          </Button>
        </CardHeader>
        <CardContent className="divide-y divide-border">
          {checklist.map((item) => (
            <div
              key={item.label}
              className="flex flex-col justify-between gap-2 py-3 first:pt-0 last:pb-0 sm:flex-row sm:items-center"
            >
              <div className="flex items-start gap-3">
                {item.ok ? (
                  <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-[var(--status-positive)]" />
                ) : (
                  <AlertTriangle className="mt-0.5 size-4 shrink-0 text-[var(--status-warning)]" />
                )}
                <div>
                  <div className="text-sm font-medium">{item.label}</div>
                  <div className="text-xs text-muted-foreground">{item.detail}</div>
                </div>
              </div>
              <Button variant="outline" size="sm" onClick={item.onClick} className="shrink-0">
                {item.actionLabel}
              </Button>
            </div>
          ))}
        </CardContent>
      </Card>
    </div>
  );
}

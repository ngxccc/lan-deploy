import { useEffect, useMemo, useRef, useState } from "react";
import {
  CheckCircle2,
  Download,
  KeyRound,
  Network,
  RefreshCw,
  ScrollText,
  Shield,
  Trash2,
} from "lucide-react";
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
  Input,
  Label,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  toast,
} from "@/index";
import { SwitchField } from "@/components/switch-field";
import { formatBytes, suggestStandalonePoolForIP } from "@/lib/api";
import { useBeforeUnload } from "@/lib/router";
import { runServerAction, serverClient } from "@/lib/server-client";
import type {
  ConsoleLogEntry,
  DHCPMode,
  ServerSnapshot,
} from "@/types/api";

interface SystemViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  consoleLogs: ConsoleLogEntry[];
  onRefreshConsole: () => void;
  onClearConsole: () => void;
  onRefreshSnapshot: () => void;
}

export function SystemView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  consoleLogs,
  onRefreshConsole,
  onClearConsole,
  onRefreshSnapshot,
}: SystemViewProps) {
  const rt = snapshot.runtime_network;
  const upd = snapshot.server_update;

  const [netMode, setNetMode] = useState<DHCPMode>(rt?.mode || snapshot.dhcp_mode || "proxy");
  const [netIface, setNetIface] = useState(rt?.interface || snapshot.interface_name || "");
  const [netIP, setNetIP] = useState(rt?.ip || snapshot.server_ip || "");
  const [netMask, setNetMask] = useState(rt?.mask || "255.255.255.0");
  const [netPoolStart, setNetPoolStart] = useState(rt?.pool_start || "");
  const [netPoolEnd, setNetPoolEnd] = useState(rt?.pool_end || "");
  const [netPxeEnabled, setNetPxeEnabled] = useState(rt ? rt.pxe_enabled : snapshot.pxe_active);
  const [netDirty, setNetDirty] = useState(false);
  const [netSaving, setNetSaving] = useState(false);
  useBeforeUnload(netDirty);

  useEffect(() => {
    if (!netDirty && rt) {
      setNetMode(rt.mode || "proxy");
      setNetIface(rt.interface || "");
      setNetIP(rt.ip || "");
      setNetMask(rt.mask || "255.255.255.0");
      setNetPoolStart(rt.pool_start || "");
      setNetPoolEnd(rt.pool_end || "");
      setNetPxeEnabled(Boolean(rt.pxe_enabled));
    }
  }, [rt, netDirty]);

  const [newPin, setNewPin] = useState("");
  const [pinSaving, setPinSaving] = useState(false);
  const [checkingUpd, setCheckingUpd] = useState(false);
  const [applyingUpd, setApplyingUpd] = useState(false);
  const [restartingUpd, setRestartingUpd] = useState(false);
  const restartTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (restartTimerRef.current !== null) {
        window.clearTimeout(restartTimerRef.current);
      }
    };
  }, []);

  function waitForRestartAndReload() {
    setRestartingUpd(true);
    const deadline = Date.now() + 45_000;
    const poll = async () => {
      if (Date.now() > deadline) {
        setRestartingUpd(false);
        toast.error("Không kết nối lại được sau khi khởi động lại. Vui lòng mở lại LAN Deploy thủ công.");
        return;
      }
      try {
        const res = await fetch("/api/auth/status", { cache: "no-store" });
        if (res.ok) {
          window.location.reload();
          return;
        }
      } catch {
        // Server is still restarting.
      }
      restartTimerRef.current = window.setTimeout(poll, 1000);
    };
    restartTimerRef.current = window.setTimeout(poll, 1500);
  }

  const [logSearch, setLogSearch] = useState("");
  const [logLevel, setLogLevel] = useState("all");
  const [autoScroll, setAutoScroll] = useState(true);
  const logEndRef = useRef<HTMLDivElement>(null);

  const filteredLogs = useMemo(() => {
    const q = logSearch.trim().toLowerCase();
    return consoleLogs.filter((entry) => {
      if (logLevel !== "all" && entry.level.toLowerCase() !== logLevel) return false;
      if (q && !entry.message.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [consoleLogs, logSearch, logLevel]);

  useEffect(() => {
    if (autoScroll && activeSubtab === "logs") {
      logEndRef.current?.scrollIntoView({ behavior: "smooth" });
    }
  }, [filteredLogs.length, autoScroll, activeSubtab]);

  function handleSelectIface(ifaceName: string) {
    setNetDirty(true);
    setNetIface(ifaceName);
    const opt = rt?.interfaces?.find((i) => i.name === ifaceName);
    if (opt) {
      setNetIP(opt.ip);
      if (opt.netmask) setNetMask(opt.netmask);
      const pool =
        opt.suggested_pool_start && opt.suggested_pool_end
          ? { start: opt.suggested_pool_start, end: opt.suggested_pool_end }
          : suggestStandalonePoolForIP(opt.ip);
      if (pool.start) setNetPoolStart(pool.start);
      if (pool.end) setNetPoolEnd(pool.end);
    }
  }

  async function handleApplyNetwork() {
    setNetSaving(true);
    await runServerAction(
      () =>
        serverClient.applyRuntimeNetwork({
          mode: netMode,
          interface: netIface,
          ip: netIP,
          pool_start: netPoolStart,
          pool_end: netPoolEnd,
          mask: netMask,
          pxe_enabled: netPxeEnabled,
          persist: true,
        }),
      {
        successMessage: (res) => {
          if (res?.pxe_state === "error" || res?.pxe_error) return "";
          if (res?.pxe_state === "standby" && res?.standby_reason) return "";
          return "Đã áp dụng cấu hình mạng PXE và lưu vào config.json";
        },
        errorMessage: "Lỗi cập nhật mạng",
        onSuccess: (res) => {
          if (res?.pxe_state === "error" || res?.pxe_error) {
            toast.error(res.pxe_error || "PXE gặp lỗi khi khởi chạy lại");
          } else if (res?.pxe_state === "standby" && res?.standby_reason) {
            toast.warning(`Đã lưu cấu hình nhưng PXE đang tạm dừng: ${res.standby_reason}`);
          }
          setNetDirty(false);
          onRefreshSnapshot();
        },
        onFinally: () => setNetSaving(false),
      }
    );
  }

  async function handleSavePin() {
    const trimmed = newPin.trim();
    if (trimmed.length < 4 || trimmed.length > 64) {
      toast.error("Mã PIN Admin phải dài từ 4 đến 64 ký tự");
      return;
    }
    setPinSaving(true);
    await runServerAction(
      () =>
        serverClient.saveConfig({
          ...snapshot.config,
          admin_pin: trimmed,
        }),
      {
        successMessage: "Đã cập nhật mã PIN Admin (các phiên LAN cũ đã được đăng xuất)",
        errorMessage: "Không thể đổi mã PIN",
        onSuccess: () => {
          setNewPin("");
          onRefreshSnapshot();
        },
        onFinally: () => setPinSaving(false),
      }
    );
  }

  async function handleCheckUpdate() {
    setCheckingUpd(true);
    await runServerAction(() => serverClient.checkServerUpdate(), {
      successMessage: (st) => st?.message || "Đã kiểm tra bản phát hành mới nhất trên GitHub",
      errorMessage: "Lỗi kiểm tra cập nhật",
      onSuccess: onRefreshSnapshot,
      onFinally: () => setCheckingUpd(false),
    });
  }

  async function handleApplyUpdate() {
    if (
      !window.confirm(
        "Áp dụng bản cập nhật Server ngay bây giờ? Nếu file thực thi thay đổi, server sẽ tự khởi động lại."
      )
    ) {
      return;
    }
    setApplyingUpd(true);
    await runServerAction(() => serverClient.applyServerUpdate(), {
      successMessage: (st) =>
        st?.message ||
        (st?.restart_required
          ? "Cập nhật thành công. Server đang tự khởi động lại..."
          : "Đã cập nhật thành công"),
      errorMessage: "Lỗi cập nhật Server",
      onSuccess: (st) => {
        if (st?.restart_required) {
          waitForRestartAndReload();
        } else {
          onRefreshSnapshot();
        }
      },
      onFinally: () => setApplyingUpd(false),
    });
  }

  const tabValue = ["network", "security", "logs"].includes(activeSubtab)
    ? activeSubtab
    : "network";

  return (
    <Tabs value={tabValue} onValueChange={onSubtabChange} className="space-y-4">
      <TabsList>
        <TabsTrigger value="network">
          <Network className="mr-1.5 size-4" />
          Mạng PXE
        </TabsTrigger>
        <TabsTrigger value="security">
          <Shield className="mr-1.5 size-4" />
          Bảo mật, Cập nhật
        </TabsTrigger>
        <TabsTrigger value="logs">
          <ScrollText className="mr-1.5 size-4" />
          Nhật ký Console
        </TabsTrigger>
      </TabsList>

      <TabsContent value="network" className="space-y-4">
        <Card>
          <CardHeader>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <CardTitle className="text-base">
                  Card mạng, dịch vụ PXE (Đổi nóng không cần tắt server)
                </CardTitle>
                <CardDescription>
                  Chuyển đổi card mạng LAN, chế độ ProxyDHCP / Standalone DHCP hoặc bật/tắt PXE trực tiếp.
                </CardDescription>
              </div>
              <Badge variant={rt?.pxe_active ? "default" : "destructive"}>
                PXE: {rt?.pxe_state || (snapshot.pxe_active ? "running" : "standby")}
              </Badge>
            </div>
          </CardHeader>
          <CardContent className="space-y-4">
            {rt?.pxe_error && (
              <Alert variant="destructive">
                <AlertDescription>{rt.pxe_error}</AlertDescription>
              </Alert>
            )}
            {rt?.standby_reason && !rt?.pxe_error && (
              <Alert>
                <AlertDescription>Tạm dừng PXE: {rt.standby_reason}</AlertDescription>
              </Alert>
            )}
            {rt?.cli_overridden && (
              <Alert>
                <AlertDescription>
                  Cấu hình mạng hiện đang được ghi đè bởi tham số dòng lệnh (CLI) lúc khởi động.
                </AlertDescription>
              </Alert>
            )}
            {rt?.busy && (
              <Alert>
                <AlertDescription>
                  Đang bận ({rt.busy_reason || "đang có máy bung ảnh"}) — tạm khóa thay đổi mạng.
                </AlertDescription>
              </Alert>
            )}

            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="sys-net-iface">Card mạng lắng nghe</Label>
                {(() => {
                  const selIface = (rt?.interfaces ?? []).find((o) => o.name === netIface);
                  const ifaceLabel = selIface
                    ? `${selIface.name} — ${selIface.ip}${selIface.netmask ? ` (${selIface.netmask})` : ""}`
                    : netIface || "--";
                  return (
                    <Select
                      value={netIface || "__none__"}
                      onValueChange={(v) => {
                        if (v && v !== "__none__") handleSelectIface(v);
                      }}
                    >
                      <SelectTrigger id="sys-net-iface">
                        <SelectValue>{ifaceLabel}</SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        {(rt?.interfaces ?? []).map((opt) => (
                          <SelectItem key={opt.name} value={opt.name}>
                            {opt.name} — {opt.ip} {opt.netmask ? `(${opt.netmask})` : ""}
                          </SelectItem>
                        ))}
                        {!rt?.interfaces?.length && (
                          <SelectItem value={netIface || "__none__"}>
                            {netIface || "--"}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  );
                })()}
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="sys-net-mode">Chế độ DHCP</Label>
                <Select
                  value={netMode}
                  onValueChange={(v) => {
                    if (v) {
                      setNetDirty(true);
                      setNetMode(v as DHCPMode);
                    }
                  }}
                >
                  <SelectTrigger id="sys-net-mode">
                    <SelectValue>
                      {netMode === "standalone"
                        ? "Standalone DHCP (mạng phòng máy cô lập, tự cấp IP)"
                        : "ProxyDHCP (chạy chung mạng có sẵn Router)"}
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="proxy">
                      ProxyDHCP (chạy chung mạng có sẵn Router)
                    </SelectItem>
                    <SelectItem value="standalone">
                      Standalone DHCP (mạng phòng máy cô lập, tự cấp IP)
                    </SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            {netMode === "standalone" && (
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
                <div className="space-y-1.5">
                  <Label htmlFor="sys-pool-start">Dải IP bắt đầu</Label>
                  <Input
                    id="sys-pool-start"
                    value={netPoolStart}
                    onChange={(e) => {
                      setNetDirty(true);
                      setNetPoolStart(e.target.value);
                    }}
                    placeholder="192.168.1.50"
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="sys-pool-end">Dải IP kết thúc</Label>
                  <Input
                    id="sys-pool-end"
                    value={netPoolEnd}
                    onChange={(e) => {
                      setNetDirty(true);
                      setNetPoolEnd(e.target.value);
                    }}
                    placeholder="192.168.1.200"
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="sys-net-mask">Subnet Mask</Label>
                  <Input
                    id="sys-net-mask"
                    value={netMask}
                    onChange={(e) => {
                      setNetDirty(true);
                      setNetMask(e.target.value);
                    }}
                    placeholder="255.255.255.0"
                  />
                </div>
              </div>
            )}

            <SwitchField
              title="Bật dịch vụ PXE / TFTP / DHCP"
              description="Tắt tạm nếu chỉ muốn dùng tính năng Quản lý phòng máy Windows Online."
              checked={netPxeEnabled}
              onCheckedChange={(v) => {
                setNetDirty(true);
                setNetPxeEnabled(v);
              }}
            />

            <div className="flex items-center gap-2">
              <Button onClick={handleApplyNetwork} disabled={netSaving || Boolean(rt?.busy)}>
                {netSaving ? "Đang áp dụng..." : "Áp dụng, lưu cấu hình mạng"}
              </Button>
              <Button
                variant="outline"
                onClick={() => {
                  setNetDirty(false);
                  onRefreshSnapshot();
                }}
              >
                <RefreshCw className="mr-1.5 size-4" />
                Làm mới
              </Button>
            </div>
          </CardContent>
        </Card>
      </TabsContent>

      <TabsContent value="security" className="space-y-4">
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
          <Card>
            <CardHeader>
              <CardTitle className="flex items-center gap-2 text-base">
                <KeyRound className="size-4" />
                Mã PIN Quản trị từ xa (LAN)
              </CardTitle>
              <CardDescription>
                Truy cập trên chính máy chủ tự động vào thẳng Admin. Các máy khác trên LAN chỉ thấy Cổng tải script cho tới khi đăng nhập bằng mã PIN này.
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-3">
              <div className="space-y-1.5">
                <Label htmlFor="sys-admin-pin">Đặt mã PIN Admin mới (4–64 ký tự)</Label>
                <div className="flex gap-2">
                  <Input
                    id="sys-admin-pin"
                    type="password"
                    autoComplete="new-password"
                    placeholder="Nhập mã PIN mới..."
                    value={newPin}
                    onChange={(e) => setNewPin(e.target.value)}
                  />
                  <Button onClick={handleSavePin} disabled={pinSaving || !newPin.trim()}>
                    {pinSaving ? "Đang lưu..." : "Đổi PIN"}
                  </Button>
                </div>
              </div>
              <p className="text-xs text-muted-foreground">
                Sau khi đổi PIN, tất cả phiên đăng nhập Admin từ các máy khác trên LAN sẽ tự động bị đăng xuất.
              </p>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <div className="flex items-center justify-between">
                <CardTitle className="flex items-center gap-2 text-base">
                  <Download className="size-4" />
                  Cập nhật LAN Deploy Server
                </CardTitle>
                <Badge
                  variant={
                    upd?.restart_required || upd?.update_available ? "default" : "secondary"
                  }
                >
                  {restartingUpd
                    ? "Đang khởi động lại..."
                    : upd?.restart_required
                      ? "Cần khởi động lại"
                      : upd?.state === "checking"
                        ? "Đang kiểm tra..."
                        : upd?.state === "updating"
                          ? "Đang cập nhật..."
                          : upd?.state === "error"
                            ? "Lỗi kiểm tra"
                            : upd?.update_available
                              ? "Có bản cập nhật mới"
                              : upd?.state === "up_to_date" || upd?.state === "updated"
                                ? "Đang ở bản mới nhất"
                                : "Chưa kiểm tra"}
                </Badge>
              </div>
              <CardDescription>
                Phiên bản hiện tại: <code className="font-mono">{upd?.current_version || "--"}</code>
                {upd?.release_name ? (
                  <>
                    {" · Mới nhất: "}
                    {upd.release_url ? (
                      <a
                        href={upd.release_url}
                        target="_blank"
                        rel="noreferrer"
                        className="underline underline-offset-2 hover:text-foreground"
                      >
                        {upd.release_name}
                      </a>
                    ) : (
                      upd.release_name
                    )}
                  </>
                ) : null}
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-3">
              {upd?.last_error && (
                <Alert variant="destructive">
                  <AlertDescription>{upd.last_error}</AlertDescription>
                </Alert>
              )}

              {upd?.message && !upd?.last_error && (
                <Alert>
                  <AlertDescription>{upd.message}</AlertDescription>
                </Alert>
              )}

              {upd?.components && upd.components.length > 0 && (
                <div className="divide-y divide-border/60 border-t border-border pt-1 text-xs">
                  {upd.components.map((comp) => (
                    <div key={comp.name} className="flex items-center justify-between gap-2 py-1.5">
                      <span className="font-mono">{comp.target_rel_path || comp.name}</span>
                      <Badge
                        variant={
                          comp.update_available
                            ? "default"
                            : comp.updated
                              ? "secondary"
                              : "outline"
                        }
                        className="text-[11px]"
                      >
                        {comp.update_available
                          ? comp.missing_locally
                            ? "Thiếu tệp"
                            : "Cần cập nhật"
                          : comp.updated
                            ? "Đã cập nhật"
                            : "Khớp SHA256"}
                      </Badge>
                    </div>
                  ))}
                </div>
              )}

              <div className="flex flex-wrap items-center gap-2">
                <Button
                  variant="outline"
                  onClick={handleCheckUpdate}
                  disabled={checkingUpd || applyingUpd || restartingUpd}
                >
                  <RefreshCw className={`mr-1.5 size-4 ${checkingUpd ? "animate-spin" : ""}`} />
                  {checkingUpd ? "Đang kiểm tra..." : "Kiểm tra bản mới"}
                </Button>
                {upd?.update_available && (
                  <Button onClick={handleApplyUpdate} disabled={applyingUpd || restartingUpd}>
                    <CheckCircle2 className="mr-1.5 size-4" />
                    {applyingUpd
                      ? "Đang cập nhật..."
                      : `Cập nhật ngay (${formatBytes(
                          (upd.components ?? [])
                            .filter((c) => c.update_available)
                            .reduce((sum, c) => sum + (c.size_bytes ?? 0), 0) ||
                            upd.asset_size_bytes
                        )})`}
                  </Button>
                )}
              </div>
              <p className="text-xs text-muted-foreground">
                Sau khi Server cập nhật xong, các máy Windows Online đang rảnh sẽ tự động cập nhật Agent theo bản mới (không cần cài tay).
              </p>
            </CardContent>
          </Card>
        </div>
      </TabsContent>

      <TabsContent value="logs" className="space-y-4">
        <Card>
          <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div>
              <CardTitle className="text-base">Console Server, nhật ký hệ thống</CardTitle>
              <CardDescription>
                Theo dõi trực tiếp log DHCP/PXE, Auth PIN, SMB, Multicast và WinAgent theo thời gian thực.
              </CardDescription>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <Button variant="outline" size="sm" onClick={onRefreshConsole}>
                <RefreshCw className="mr-1.5 size-3.5" />
                Tải lại
              </Button>
              <Button variant="outline" size="sm" onClick={onClearConsole}>
                <Trash2 className="mr-1.5 size-3.5" />
                Xóa màn hình
              </Button>
            </div>
          </CardHeader>
          <CardContent className="space-y-3">
            <div className="flex flex-wrap items-center gap-2">
              <Input
                placeholder="Lọc theo từ khóa (IP, MAC, Auth, UWF, PXE)..."
                value={logSearch}
                onChange={(e) => setLogSearch(e.target.value)}
                className="max-w-sm"
              />
              <Select
                value={logLevel}
                onValueChange={(v) => {
                  if (v) setLogLevel(v);
                }}
              >
                <SelectTrigger className="w-[160px]">
                  <SelectValue>
                    {logLevel === "info"
                      ? "Info"
                      : logLevel === "ok"
                        ? "Thành công"
                        : logLevel === "warn"
                          ? "Cảnh báo"
                          : logLevel === "err"
                            ? "Lỗi"
                            : "Tất cả mức độ"}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">Tất cả mức độ</SelectItem>
                  <SelectItem value="info">Info</SelectItem>
                  <SelectItem value="ok">Thành công</SelectItem>
                  <SelectItem value="warn">Cảnh báo</SelectItem>
                  <SelectItem value="err">Lỗi</SelectItem>
                </SelectContent>
              </Select>
              <label className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
                <Switch checked={autoScroll} onCheckedChange={(v) => setAutoScroll(Boolean(v))} />
                Tự cuộn xuống cuối
              </label>
            </div>

            <div className="h-[460px] overflow-y-auto rounded-lg border border-border bg-black/90 p-3 font-mono text-xs text-zinc-200">
              {filteredLogs.length === 0 ? (
                <div className="py-8 text-center text-zinc-500">
                  Chưa có dòng nhật ký nào khớp bộ lọc.
                </div>
              ) : (
                filteredLogs.map((entry) => (
                  <div
                    key={entry.seq}
                    className={`whitespace-pre-wrap break-all py-0.5 leading-relaxed ${
                      entry.level === "err" || entry.level === "error"
                        ? "text-red-400"
                        : entry.level === "warn"
                          ? "text-amber-300"
                          : entry.level === "ok"
                            ? "text-emerald-400"
                            : "text-zinc-200"
                    }`}
                  >
                    <span className="mr-2 text-zinc-500">{entry.timestamp}</span>
                    {entry.message}
                  </div>
                ))
              )}
              <div ref={logEndRef} />
            </div>
          </CardContent>
        </Card>
      </TabsContent>
    </Tabs>
  );
}

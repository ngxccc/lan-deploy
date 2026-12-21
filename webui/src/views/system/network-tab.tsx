import { useEffect, useState } from "react";
import { RefreshCw } from "lucide-react";
import {
  Alert,
  AlertDescription,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Input,
  Label,
  toast,
} from "@/index";
import { PxeStatusBadge } from "@/components/pxe-status-badge";
import { SelectField } from "@/components/select-field";
import { SwitchField } from "@/components/switch-field";
import { suggestStandalonePoolForIP } from "@/lib/api";
import { useBeforeUnload } from "@/lib/router";
import { runServerAction, serverClient } from "@/lib/server-client";
import type { DHCPMode, ServerSnapshot } from "@/types/api";

interface NetworkTabProps {
  snapshot: ServerSnapshot;
  onRefreshSnapshot: () => void;
}

const DHCP_MODE_OPTIONS = [
  { value: "proxy", label: "ProxyDHCP (chạy chung mạng có sẵn Router)" },
  { value: "standalone", label: "Standalone DHCP (mạng phòng máy cô lập, tự cấp IP)" },
];

export function NetworkTab({ snapshot, onRefreshSnapshot }: NetworkTabProps) {
  const rt = snapshot.runtime_network;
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
        warningMessage: (res) =>
          res?.pxe_state === "standby" && res?.standby_reason
            ? `Đã lưu cấu hình nhưng PXE đang tạm dừng: ${res.standby_reason}`
            : undefined,
        successMessage: (res) =>
          res?.pxe_state === "error" || res?.pxe_error
            ? ""
            : "Đã áp dụng cấu hình mạng PXE và lưu vào config.json",
        errorMessage: "Lỗi cập nhật mạng",
        onSuccess: (res) => {
          if (res?.pxe_state === "error" || res?.pxe_error) {
            toast.error(res.pxe_error || "PXE gặp lỗi khi khởi chạy lại");
          }
          setNetDirty(false);
          onRefreshSnapshot();
        },
        onFinally: () => setNetSaving(false),
      }
    );
  }

  const ifaceOptions = rt?.interfaces?.length
    ? rt.interfaces.map((opt) => ({
        value: opt.name,
        label: `${opt.name} — ${opt.ip}${opt.netmask ? ` (${opt.netmask})` : ""}`,
      }))
    : [{ value: netIface || "__none__", label: netIface || "--" }];

  return (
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
          <PxeStatusBadge
            pxeState={rt?.pxe_state}
            pxeActive={rt?.pxe_active ?? snapshot.pxe_active}
            mode="state"
          />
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
            <SelectField
              id="sys-net-iface"
              value={netIface || "__none__"}
              onValueChange={(v) => {
                if (v && v !== "__none__") handleSelectIface(v);
              }}
              options={ifaceOptions}
              placeholder="--"
            />
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="sys-net-mode">Chế độ DHCP</Label>
            <SelectField
              id="sys-net-mode"
              value={netMode}
              onValueChange={(v) => {
                setNetDirty(true);
                setNetMode(v as DHCPMode);
              }}
              options={DHCP_MODE_OPTIONS}
            />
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
  );
}

import { useMemo, useState } from "react";
import { ArrowUpDown, Radar, Wrench } from "lucide-react";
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
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  toast,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { ipToNumber, naturalCompare } from "@/lib/api";
import { runServerAction, serverClient } from "@/lib/server-client";
import type { LANScanHost, LANScanReport } from "@/types/api";

type SortKey = "ip" | "name" | "ping" | "smb" | "status";

interface LANScanTabProps {
  lanScan?: LANScanReport | null;
  onRefreshSnapshot: () => void;
}

export function LANScanTab({ lanScan, onRefreshSnapshot }: LANScanTabProps) {
  const [lanSearch, setLanSearch] = useState("");
  const [lanFilter, setLanFilter] = useState("all");
  const [sortKey, setSortKey] = useState<SortKey>("ip");
  const [sortAsc, setSortAsc] = useState(true);
  const [scanning, setScanning] = useState(false);

  async function triggerLANScan() {
    setScanning(true);
    await runServerAction(() => serverClient.triggerLANScan(), {
      successMessage: (res) =>
        res?.subnet
          ? `Đang quét mạng LAN ${res.subnet}...`
          : "Đã bắt đầu quét toàn mạng LAN...",
      errorMessage: "Lỗi quét mạng LAN",
      onSuccess: (res) => {
        if (res?.error) toast.warning(res.error);
        onRefreshSnapshot();
      },
      onFinally: () => setScanning(false),
    });
  }

  function handleSort(key: SortKey) {
    if (sortKey === key) {
      setSortAsc(!sortAsc);
    } else {
      setSortKey(key);
      setSortAsc(true);
    }
  }

  const isHostOnline = (h: LANScanHost) => Boolean(h.ping_ok || h.smb_open || h.rdp_open);
  const hostStatusText = (h: LANScanHost) =>
    h.is_server
      ? "Server"
      : h.firewall_suspected
        ? "Nghi chặn Firewall"
        : isHostOnline(h)
          ? "Online"
          : "Offline";

  const filteredHosts = useMemo(() => {
    const hosts = lanScan?.hosts ?? [];
    const q = lanSearch.trim().toLowerCase();
    const list = hosts.filter((h: LANScanHost) => {
      if (lanFilter === "online" && !isHostOnline(h)) return false;
      if (lanFilter === "firewall" && !h.firewall_suspected) return false;
      if (lanFilter === "smb" && !h.smb_open) return false;
      if (q) {
        const hay = `${h.ip} ${h.mac || ""} ${h.hostname || ""} ${h.known_name || ""}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    return [...list].sort((a, b) => {
      let cmp = 0;
      switch (sortKey) {
        case "ip":
          cmp = ipToNumber(a.ip) - ipToNumber(b.ip);
          break;
        case "name":
          cmp = naturalCompare(
            a.known_name || a.hostname || "",
            b.known_name || b.hostname || ""
          );
          break;
        case "ping":
          cmp = (a.ping_ok ? (a.ping_rtt_ms ?? 0) : 99999) - (b.ping_ok ? (b.ping_rtt_ms ?? 0) : 99999);
          break;
        case "smb":
          cmp = Number(Boolean(b.smb_open)) - Number(Boolean(a.smb_open));
          break;
        case "status":
          cmp = naturalCompare(hostStatusText(a), hostStatusText(b));
          break;
      }
      return sortAsc ? cmp : -cmp;
    });
  }, [lanScan?.hosts, lanSearch, lanFilter, sortKey, sortAsc]);

  return (
    <Card>
      <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <CardTitle className="text-base">Quét toàn mạng LAN, chẩn đoán Firewall</CardTitle>
          <CardDescription>
            {lanScan?.subnet
              ? `Subnet ${lanScan.subnet} · ${lanScan.online_count}/${lanScan.scanned_hosts || lanScan.online_count} online · ${lanScan.known_count} máy đã biết · ${lanScan.firewall_suspected_count} nghi chặn Firewall`
              : "Quét toàn bộ dải mạng LAN để phát hiện máy đang bật, máy chặn Ping/SMB hoặc chưa cài Agent."}
          </CardDescription>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button onClick={triggerLANScan} disabled={scanning || Boolean(lanScan?.scanning)}>
            <Radar className={`mr-1.5 size-4 ${lanScan?.scanning ? "animate-spin" : ""}`} />
            {lanScan?.scanning ? "Đang quét LAN..." : "Quét toàn mạng LAN"}
          </Button>
          <a
            href={lanScan?.fix_cmd_url || "/lan/fix.cmd"}
            download
            className="inline-flex h-9 items-center justify-center gap-1.5 rounded-md border border-border px-3 text-sm font-medium hover:bg-accent"
          >
            <Wrench className="size-4" />
            Tải Fix LAN (.cmd)
          </a>
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        {lanScan?.error && (
          <Alert variant="destructive">
            <AlertDescription>{lanScan.error}</AlertDescription>
          </Alert>
        )}

        <div className="flex flex-wrap gap-2">
          <Input
            placeholder="Lọc theo IP, MAC, tên máy..."
            value={lanSearch}
            onChange={(e) => setLanSearch(e.target.value)}
            className="max-w-xs"
          />
          <Select
            value={lanFilter}
            onValueChange={(v) => {
              if (v) setLanFilter(v);
            }}
          >
            <SelectTrigger className="w-[190px]">
              <SelectValue>
                {lanFilter === "online"
                  ? "Đang Online"
                  : lanFilter === "firewall"
                    ? "Nghi chặn Firewall"
                    : lanFilter === "smb"
                      ? "Mở SMB 445"
                      : "Tất cả trạng thái"}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">Tất cả trạng thái</SelectItem>
              <SelectItem value="online">Đang Online</SelectItem>
              <SelectItem value="firewall">Nghi chặn Firewall</SelectItem>
              <SelectItem value="smb">Mở SMB 445</SelectItem>
            </SelectContent>
          </Select>
        </div>

        {filteredHosts.length === 0 ? (
          <EmptyState>
            Chưa có dữ liệu quét — bấm <strong>Quét toàn mạng LAN</strong> để bắt đầu.
          </EmptyState>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead>
                <tr className="border-b border-border text-xs text-muted-foreground">
                  {(
                    [
                      ["ip", "Địa chỉ IP"],
                      ["name", "Tên máy / MAC"],
                      ["ping", "Ping"],
                      ["smb", "SMB 445"],
                      ["status", "Trạng thái"],
                    ] as Array<[SortKey, string]>
                  ).map(([k, lbl]) => (
                    <th key={k} className="py-2 pr-3">
                      <button
                        type="button"
                        onClick={() => handleSort(k)}
                        className="inline-flex items-center gap-1 font-semibold hover:text-foreground"
                      >
                        {lbl}
                        <ArrowUpDown className="size-3" />
                      </button>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody className="divide-y divide-border">
                {filteredHosts.map((h) => (
                  <tr key={h.ip} className="hover:bg-muted/30">
                    <td className="py-2 pr-3 font-mono text-xs">{h.ip}</td>
                    <td className="py-2 pr-3">
                      <div className="text-xs font-medium">
                        {h.known_name || h.hostname || "--"}
                      </div>
                      <div className="font-mono text-[11px] text-muted-foreground">
                        {h.mac || "--"}
                      </div>
                    </td>
                    <td className="py-2 pr-3 font-mono text-xs">
                      {h.ping_ok ? `${h.ping_rtt_ms} ms` : "--"}
                    </td>
                    <td className="py-2 pr-3">
                      <Badge variant={h.smb_open ? "default" : "outline"} className="text-[11px]">
                        {h.smb_open ? "Mở" : "Đóng"}
                      </Badge>
                    </td>
                    <td className="py-2 pr-3">
                      <div className="flex flex-wrap gap-1">
                        {h.is_server && <Badge>Server</Badge>}
                        {h.rdp_open && <Badge variant="outline">RDP 3389</Badge>}
                        {h.firewall_suspected && (
                          <Badge variant="destructive">Nghi chặn Firewall</Badge>
                        )}
                        {!h.is_server && !h.firewall_suspected && (
                          <Badge variant="secondary">
                            {isHostOnline(h) ? "Online" : "Offline"}
                          </Badge>
                        )}
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

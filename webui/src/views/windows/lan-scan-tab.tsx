import { useMemo, useState } from "react";
import { ArrowUpDown, Radar, Wrench } from "lucide-react";
import {
  Alert,
  AlertDescription,
  Badge,
  Button,
  buttonVariants,
  Card,
  CardContent,
  cn,
  Input,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  toast,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { SectionCardHeader } from "@/components/section-card-header";
import { SelectField } from "@/components/select-field";

import { ipToNumber, naturalCompare } from "@/lib/api";
import { runServerAction, serverClient } from "@/lib/server-client";
import type { LANScanHost, LANScanReport } from "@/types/api";

const LAN_FILTER_OPTIONS = [
  { value: "all", label: "Tất cả trạng thái" },
  { value: "online", label: "Đang Online" },
  { value: "firewall", label: "Nghi chặn Firewall" },
  { value: "smb", label: "Mở SMB 445" },
];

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
      <SectionCardHeader
        title="Quét toàn mạng LAN, chẩn đoán Firewall"
        description={
          lanScan?.subnet
            ? `Subnet ${lanScan.subnet} · ${lanScan.online_count}/${lanScan.scanned_hosts || lanScan.online_count} online · ${lanScan.known_count} máy đã biết · ${lanScan.firewall_suspected_count} nghi chặn Firewall`
            : "Quét toàn bộ dải mạng LAN để phát hiện máy đang bật, máy chặn Ping/SMB hoặc chưa cài Agent."
        }
        actions={
          <>
            <Button onClick={triggerLANScan} disabled={scanning || Boolean(lanScan?.scanning)}>
              <Radar className={`mr-1.5 size-4 ${lanScan?.scanning ? "animate-spin" : ""}`} />
              {lanScan?.scanning ? "Đang quét LAN..." : "Quét toàn mạng LAN"}
            </Button>
            <a
              href={lanScan?.fix_cmd_url || "/lan/fix.cmd"}
              download
              className={cn(buttonVariants({ variant: "outline" }), "gap-1.5")}
            >
              <Wrench className="size-4" />
              Tải Fix LAN (.cmd)
            </a>
          </>
        }
      />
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
          <SelectField
            value={lanFilter}
            onValueChange={setLanFilter}
            options={LAN_FILTER_OPTIONS}
            triggerClassName="w-[190px]"
          />
        </div>

        {filteredHosts.length === 0 ? (
          <EmptyState>
            Chưa có dữ liệu quét — bấm <strong>Quét toàn mạng LAN</strong> để bắt đầu.
          </EmptyState>
        ) : (
          <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  {(
                    [
                      ["ip", "Địa chỉ IP"],
                      ["name", "Tên máy / MAC"],
                      ["ping", "Ping"],
                      ["smb", "SMB 445"],
                      ["status", "Trạng thái"],
                    ] as Array<[SortKey, string]>
                  ).map(([k, lbl]) => (
                    <TableHead key={k}>
                      <button
                        type="button"
                        onClick={() => handleSort(k)}
                        className="inline-flex items-center gap-1 font-semibold hover:text-foreground"
                      >
                        {lbl}
                        <ArrowUpDown className="size-3" />
                      </button>
                    </TableHead>
                  ))}
                </TableRow>
              </TableHeader>
              <TableBody>
                {filteredHosts.map((h) => (
                  <TableRow key={h.ip}>
                    <TableCell className="py-2 font-mono text-xs">{h.ip}</TableCell>
                    <TableCell className="py-2">
                      <div className="text-xs font-medium">
                        {h.known_name || h.hostname || "--"}
                      </div>
                      <div className="font-mono text-[11px] text-muted-foreground">
                        {h.mac || "--"}
                      </div>
                    </TableCell>
                    <TableCell className="py-2 font-mono text-xs">
                      {h.ping_ok ? `${h.ping_rtt_ms} ms` : "--"}
                    </TableCell>
                    <TableCell className="py-2">
                      <Badge variant={h.smb_open ? "default" : "outline"} className="text-[11px]">
                        {h.smb_open ? "Mở" : "Đóng"}
                      </Badge>
                    </TableCell>
                    <TableCell className="py-2">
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
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}

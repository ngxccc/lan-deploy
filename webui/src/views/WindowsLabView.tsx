import { useMemo, useState } from "react";
import {
  ArrowUpDown,
  Download,
  FileText,
  Flame,
  Import,
  MonitorCheck,
  Play,
  Radar,
  ShieldCheck,
  Snowflake,
  Trash2,
  Wrench,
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
  Checkbox,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  Progress,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  toast,
} from "@/index";
import {
  apiRequest,
  getUWFBadge,
  groupBuiltinTasks,
  ipToNumber,
  naturalCompare,
} from "@/lib/api";
import type {
  LANScanHost,
  ServerSnapshot,
  WinAgentCustomSelection,
} from "@/types/api";

interface WindowsLabViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  onRefreshSnapshot: () => void;
}

type SortKey = "ip" | "name" | "ping" | "smb" | "status";

export function WindowsLabView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  onRefreshSnapshot,
}: WindowsLabViewProps) {
  const agents = snapshot.win_agents ?? [];
  const catalog = snapshot.post_install;
  const lanScan = snapshot.lan_scan;

  // Selection for Online Windows Agents
  const [selectedIDs, setSelectedIDs] = useState<string[]>([]);
  const [dispatching, setDispatching] = useState(false);

  // Task Picker State (ad-hoc run on online machines)
  const [pickerTab, setPickerTab] = useState("apps");
  const [selWinget, setSelWinget] = useState<string[]>([]);
  const [customWinget, setCustomWinget] = useState("");
  const [selScripts, setSelScripts] = useState<string[]>([]);
  const [includeOffice365, setIncludeOffice365] = useState(false);
  const [selUtilities, setSelUtilities] = useState<string[]>([]);
  const [onlineDrivers, setOnlineDrivers] = useState(false);
  const [driverPack, setDriverPack] = useState("");
  const [lanFix, setLanFix] = useState(false);

  // Agent Log Modal
  const [logModalOpen, setLogModalOpen] = useState(false);
  const [logModalTitle, setLogModalTitle] = useState("");
  const [logModalContent, setLogModalContent] = useState("");

  // LAN Scanner State
  const [lanSearch, setLanSearch] = useState("");
  const [lanFilter, setLanFilter] = useState("all");
  const [sortKey, setSortKey] = useState<SortKey>("ip");
  const [sortAsc, setSortAsc] = useState(true);
  const [scanning, setScanning] = useState(false);

  const groupedUtilities = useMemo(
    () => groupBuiltinTasks(catalog?.builtin_tasks ?? []),
    [catalog?.builtin_tasks]
  );

  const onlineAgentIDs = useMemo(
    () => agents.filter((a) => a.state !== "offline").map((a) => a.id),
    [agents]
  );

  const effectiveSelected = useMemo(
    () => selectedIDs.filter((id) => agents.some((a) => a.id === id)),
    [selectedIDs, agents]
  );

  function toggleAgent(id: string) {
    setSelectedIDs((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]
    );
  }

  function toggleAllOnline() {
    if (effectiveSelected.length === onlineAgentIDs.length && onlineAgentIDs.length > 0) {
      setSelectedIDs([]);
    } else {
      setSelectedIDs(onlineAgentIDs);
    }
  }

  function toggleItem(list: string[], setter: (v: string[]) => void, value: string) {
    setter(list.includes(value) ? list.filter((x) => x !== value) : [...list, value]);
  }

  function loadFromPostInstallTemplate() {
    const pi = snapshot.config.post_install;
    if (!pi) return;
    setSelWinget([...(pi.winget_packages ?? [])]);
    setSelScripts([...(pi.scripts ?? [])]);
    setIncludeOffice365(Boolean(pi.office365?.enabled));
    setSelUtilities([...(pi.builtin_tasks ?? [])]);
    setOnlineDrivers(Boolean(pi.online_drivers));
    setDriverPack(pi.driver_pack || "");
    toast.success("Đã nạp sẵn danh sách tác vụ từ mẫu Post-Install");
  }

  function buildSelection(): WinAgentCustomSelection {
    const extraWinget = customWinget
      .split(/[\s,;]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    return {
      winget_packages: Array.from(new Set([...selWinget, ...extraWinget])),
      scripts: selScripts,
      include_office365: includeOffice365,
      builtin_tasks: selUtilities,
      online_drivers: onlineDrivers,
      driver_pack: driverPack || undefined,
      lan_fix: lanFix,
    };
  }

  async function dispatchAction(
    agentIDs: string[],
    action: "run_tasks" | "uwf_freeze" | "uwf_unfreeze" | "uninstall"
  ) {
    if (agentIDs.length === 0) {
      toast.error("Hãy chọn ít nhất 1 máy Windows Online");
      return;
    }
    if (
      action === "uwf_freeze" &&
      !window.confirm(
        `Bật đóng băng ổ C: (UWF) trên ${agentIDs.length} máy đã chọn? Các máy hỗ trợ (Enterprise/LTSC) sẽ tự động khởi động lại.`
      )
    ) {
      return;
    }
    if (
      action === "uwf_unfreeze" &&
      !window.confirm(
        `Mở băng (tắt UWF) trên ${agentIDs.length} máy đã chọn? Các máy sẽ khởi động lại để lưu thay đổi.`
      )
    ) {
      return;
    }
    if (
      action === "uninstall" &&
      !window.confirm(`Gỡ cài đặt LAN Deploy Agent trên ${agentIDs.length} máy đã chọn?`)
    ) {
      return;
    }

    const body: Record<string, unknown> = { agent_ids: agentIDs, action };
    if (action === "run_tasks") {
      const sel = buildSelection();
      const hasAny =
        (sel.winget_packages?.length || 0) > 0 ||
        (sel.scripts?.length || 0) > 0 ||
        sel.include_office365 ||
        (sel.builtin_tasks?.length || 0) > 0 ||
        sel.online_drivers ||
        Boolean(sel.driver_pack) ||
        sel.lan_fix;
      if (!hasAny) {
        toast.error("Hãy chọn ít nhất 1 mục trong Bộ chọn tác vụ trước khi đẩy xuống máy");
        return;
      }
      body.selection = sel;
    }

    setDispatching(true);
    try {
      await apiRequest("/api/win-agents/dispatch", {
        method: "POST",
        body: JSON.stringify(body),
      });
      toast.success(`Đã gửi lệnh "${action}" tới ${agentIDs.length} máy Windows`);
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Không thể gửi lệnh");
    } finally {
      setDispatching(false);
    }
  }

  async function openAgentLog(id: string, name: string) {
    setLogModalTitle(`Nhật ký Agent — ${name}`);
    setLogModalContent("Đang tải nhật ký...");
    setLogModalOpen(true);
    try {
      const text = await apiRequest<string>(
        `/api/win-agents/${encodeURIComponent(id)}/logs`
      );
      setLogModalContent(typeof text === "string" ? text : JSON.stringify(text, null, 2));
    } catch (err) {
      setLogModalContent(`Lỗi tải log: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  async function triggerLANScan() {
    setScanning(true);
    try {
      await apiRequest("/api/lan/scan", { method: "POST" });
      toast.success("Đã bắt đầu quét toàn mạng LAN...");
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi quét mạng LAN");
    } finally {
      setScanning(false);
    }
  }

  function handleSort(key: SortKey) {
    if (sortKey === key) {
      setSortAsc(!sortAsc);
    } else {
      setSortKey(key);
      setSortAsc(true);
    }
  }

  const filteredHosts = useMemo(() => {
    const hosts = lanScan?.hosts ?? [];
    const q = lanSearch.trim().toLowerCase();
    const list = hosts.filter((h: LANScanHost) => {
      if (lanFilter === "online" && !h.online) return false;
      if (lanFilter === "firewall" && h.status !== "firewall_suspected") return false;
      if (lanFilter === "agent" && !h.win_agent_online) return false;
      if (q) {
        const hay = `${h.ip} ${h.mac || ""} ${h.hostname || ""} ${h.label || ""}`.toLowerCase();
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
          cmp = naturalCompare(a.label || a.hostname || "", b.label || b.hostname || "");
          break;
        case "ping":
          cmp = (a.ping_ms ?? 99999) - (b.ping_ms ?? 99999);
          break;
        case "smb":
          cmp = Number(Boolean(b.smb_open)) - Number(Boolean(a.smb_open));
          break;
        case "status":
          cmp = naturalCompare(a.status || "", b.status || "");
          break;
      }
      return sortAsc ? cmp : -cmp;
    });
  }, [lanScan?.hosts, lanSearch, lanFilter, sortKey, sortAsc]);

  const tabValue = ["online", "lanscan", "scripts"].includes(activeSubtab)
    ? activeSubtab
    : "online";

  return (
    <div className="space-y-4">
      <Tabs value={tabValue} onValueChange={onSubtabChange} className="space-y-4">
        <TabsList>
          <TabsTrigger value="online">
            <MonitorCheck className="mr-1.5 size-4" />
            Máy đang Online ({agents.length})
          </TabsTrigger>
          <TabsTrigger value="lanscan">
            <Radar className="mr-1.5 size-4" />
            Quét mạng LAN &amp; Firewall
          </TabsTrigger>
          <TabsTrigger value="scripts">
            <Download className="mr-1.5 size-4" />
            Bộ cài Agent &amp; Script
          </TabsTrigger>
        </TabsList>

        {/* Sub-tab 1: Online Windows Agents + UWF + Ad-hoc Task Picker */}
        <TabsContent value="online" className="space-y-4">
          <Card>
            <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div>
                <CardTitle className="text-base">Danh sách máy Windows đang kết nối</CardTitle>
                <CardDescription>
                  Chọn 1 hoặc nhiều máy để đẩy phần mềm/tiện ích chạy ngay, hoặc bật/tắt đóng băng ổ C: (UWF) 1-click.
                </CardDescription>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  size="sm"
                  disabled={dispatching || effectiveSelected.length === 0}
                  onClick={() => dispatchAction(effectiveSelected, "run_tasks")}
                >
                  <Play className="mr-1.5 size-3.5" />
                  Đẩy tác vụ ({effectiveSelected.length})
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={dispatching || effectiveSelected.length === 0}
                  onClick={() => dispatchAction(effectiveSelected, "uwf_freeze")}
                >
                  <Snowflake className="mr-1.5 size-3.5" />
                  Bật đóng băng (UWF)
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={dispatching || effectiveSelected.length === 0}
                  onClick={() => dispatchAction(effectiveSelected, "uwf_unfreeze")}
                >
                  <Flame className="mr-1.5 size-3.5" />
                  Mở băng (UWF)
                </Button>
                <Button
                  size="sm"
                  variant="destructive"
                  disabled={dispatching || effectiveSelected.length === 0}
                  onClick={() => dispatchAction(effectiveSelected, "uninstall")}
                >
                  <Trash2 className="mr-1.5 size-3.5" />
                  Gỡ Agent
                </Button>
              </div>
            </CardHeader>
            <CardContent>
              {agents.length === 0 ? (
                <div className="rounded-lg border border-dashed border-border py-10 text-center text-sm text-muted-foreground">
                  Chưa có máy Windows nào kết nối. Chuyển sang tab <strong>Bộ cài Agent &amp; Script</strong> để tải file <code>lan-deploy-install-agent.cmd</code> chạy trên máy trạm.
                </div>
              ) : (
                <div className="overflow-x-auto">
                  <table className="w-full text-left text-sm">
                    <thead>
                      <tr className="border-b border-border text-xs text-muted-foreground">
                        <th className="w-10 py-2 pr-2">
                          <Checkbox
                            checked={
                              onlineAgentIDs.length > 0 &&
                              effectiveSelected.length === onlineAgentIDs.length
                            }
                            onCheckedChange={toggleAllOnline}
                          />
                        </th>
                        <th className="py-2 pr-3">Máy tính / IP</th>
                        <th className="py-2 pr-3">Hệ điều hành &amp; Đóng băng UWF</th>
                        <th className="py-2 pr-3">Trạng thái &amp; Tiến độ</th>
                        <th className="py-2 text-right">Thao tác</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {agents.map((a) => {
                        const reg = a.registration || ({} as typeof a.registration);
                        const uwf = getUWFBadge(reg.uwf_state);
                        const checked = effectiveSelected.includes(a.id);
                        return (
                          <tr key={a.id} className="hover:bg-muted/30">
                            <td className="py-2.5 pr-2">
                              <Checkbox
                                checked={checked}
                                onCheckedChange={() => toggleAgent(a.id)}
                              />
                            </td>
                            <td className="py-2.5 pr-3">
                              <div className="font-medium">
                                {a.display_name || reg.hostname || a.id}
                              </div>
                              <div className="font-mono text-xs text-muted-foreground">
                                {reg.ip || "--"} · v{reg.agent_version || "?"}
                              </div>
                            </td>
                            <td className="py-2.5 pr-3">
                              <div className="text-xs">{reg.os_version || "--"}</div>
                              <div className="mt-1">
                                <Badge
                                  variant={
                                    uwf.tone === "danger"
                                      ? "destructive"
                                      : uwf.tone === "positive"
                                        ? "default"
                                        : "secondary"
                                  }
                                  className="text-[11px]"
                                >
                                  {uwf.label}
                                </Badge>
                              </div>
                            </td>
                            <td className="py-2.5 pr-3">
                              <div className="flex items-center gap-2">
                                <Badge
                                  variant={
                                    a.state === "running"
                                      ? "default"
                                      : a.state === "failed"
                                        ? "destructive"
                                        : "outline"
                                  }
                                >
                                  {a.state}
                                </Badge>
                                {a.current_step && (
                                  <span className="max-w-[220px] truncate text-xs text-muted-foreground">
                                    {a.current_step}
                                  </span>
                                )}
                              </div>
                              {a.state === "running" && (
                                <Progress
                                  value={Math.round(a.progress_percent || 0)}
                                  className="mt-1.5 h-1.5 w-40"
                                />
                              )}
                              {a.last_error && (
                                <div className="mt-1 max-w-[260px] truncate text-xs text-destructive">
                                  {a.last_error}
                                </div>
                              )}
                            </td>
                            <td className="py-2.5 text-right">
                              <div className="inline-flex items-center gap-1.5">
                                <Button
                                  size="sm"
                                  variant="outline"
                                  disabled={!a.has_log}
                                  onClick={() =>
                                    openAgentLog(a.id, a.display_name || reg.hostname || a.id)
                                  }
                                >
                                  <FileText className="mr-1 size-3.5" />
                                  Log
                                </Button>
                                <Button
                                  size="sm"
                                  variant="ghost"
                                  onClick={() => dispatchAction([a.id], "uninstall")}
                                >
                                  Gỡ
                                </Button>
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

          {/* Ad-Hoc Task Picker */}
          <Card>
            <CardHeader className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
              <div>
                <CardTitle className="text-base">
                  Bộ chọn tác vụ chạy ngay (One-off — không làm thay đổi cấu hình PXE)
                </CardTitle>
                <CardDescription>
                  Tích chọn các mục cần đẩy ngay xuống các máy Windows Online đã chọn ở bảng trên.
                </CardDescription>
              </div>
              <Button variant="outline" size="sm" onClick={loadFromPostInstallTemplate}>
                <Import className="mr-1.5 size-3.5" />
                Nạp từ mẫu Post-Install
              </Button>
            </CardHeader>
            <CardContent>
              <Tabs value={pickerTab} onValueChange={setPickerTab} className="space-y-4">
                <TabsList>
                  <TabsTrigger value="apps">
                    Ứng dụng, Office &amp; Scripts ({selWinget.length + selScripts.length + (includeOffice365 ? 1 : 0)})
                  </TabsTrigger>
                  <TabsTrigger value="utilities">
                    Tiện ích Windows ({selUtilities.length})
                  </TabsTrigger>
                  <TabsTrigger value="drivers">
                    Drivers &amp; Sửa LAN ({(onlineDrivers ? 1 : 0) + (driverPack ? 1 : 0) + (lanFix ? 1 : 0)})
                  </TabsTrigger>
                </TabsList>

                <TabsContent value="apps" className="space-y-4">
                  <div className="space-y-2">
                    <Label>Ứng dụng cài nhanh (Winget-Lite Direct HTTPS)</Label>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
                      {(catalog?.winget_presets ?? []).map((p) => (
                        <label
                          key={p.id}
                          className="flex cursor-pointer items-center gap-2 rounded-md border border-border px-3 py-2 text-xs hover:bg-muted/40"
                        >
                          <Checkbox
                            checked={selWinget.includes(p.id)}
                            onCheckedChange={() => toggleItem(selWinget, setSelWinget, p.id)}
                          />
                          <span className="truncate font-medium">{p.name}</span>
                        </label>
                      ))}
                    </div>
                    <Input
                      placeholder="Thêm Winget Package ID khác (cách nhau dấu phẩy, VD: Git.Git, Python.Python.3.12)"
                      value={customWinget}
                      onChange={(e) => setCustomWinget(e.target.value)}
                    />
                  </div>

                  <div className="flex items-center justify-between rounded-lg border border-border p-3">
                    <div>
                      <div className="text-sm font-medium">Cài đặt Microsoft Office 365 / Office Suite (LAN ODT)</div>
                      <div className="text-xs text-muted-foreground">
                        Dùng bộ cài đã tải sẵn ở phần cấu hình Office 365 trên Server.
                      </div>
                    </div>
                    <Switch
                      checked={includeOffice365}
                      onCheckedChange={(v) => setIncludeOffice365(Boolean(v))}
                    />
                  </div>

                  {(catalog?.scripts?.length || 0) > 0 && (
                    <div className="space-y-2">
                      <Label>Scripts tùy chỉnh trong postinstall/scripts/</Label>
                      <div className="flex flex-wrap gap-2">
                        {catalog.scripts.map((s) => (
                          <label
                            key={s.name}
                            className="flex cursor-pointer items-center gap-2 rounded-md border border-border px-3 py-1.5 font-mono text-xs hover:bg-muted/40"
                          >
                            <Checkbox
                              checked={selScripts.includes(s.name)}
                              onCheckedChange={() => toggleItem(selScripts, setSelScripts, s.name)}
                            />
                            {s.name}
                          </label>
                        ))}
                      </div>
                    </div>
                  )}
                </TabsContent>

                <TabsContent value="utilities" className="space-y-4">
                  <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                    {groupedUtilities.map((grp) => (
                      <div key={grp.key} className="space-y-2 rounded-lg border border-border p-3">
                        <div className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                          {grp.label}
                        </div>
                        <div className="space-y-1.5">
                          {grp.items.map((t) => (
                            <label
                              key={t.id}
                              className="flex cursor-pointer items-start gap-2 text-xs"
                            >
                              <Checkbox
                                checked={selUtilities.includes(t.id)}
                                onCheckedChange={() =>
                                  toggleItem(selUtilities, setSelUtilities, t.id)
                                }
                                className="mt-0.5"
                              />
                              <span>{t.name}</span>
                            </label>
                          ))}
                        </div>
                      </div>
                    ))}
                  </div>
                </TabsContent>

                <TabsContent value="drivers" className="space-y-3">
                  <div className="flex items-center justify-between rounded-lg border border-border p-3">
                    <div>
                      <div className="text-sm font-medium">Tự động cài Driver thiếu qua Windows Update Online</div>
                      <div className="text-xs text-muted-foreground">
                        Quét thiết bị thiếu driver và cài trực tiếp từ Microsoft Update Catalog.
                      </div>
                    </div>
                    <Switch
                      checked={onlineDrivers}
                      onCheckedChange={(v) => setOnlineDrivers(Boolean(v))}
                    />
                  </div>

                  {(catalog?.drivers?.length || 0) > 0 && (
                    <div className="space-y-1.5">
                      <Label htmlFor="wa-driver-pack">Hoặc chọn gói Driver Offline (postinstall/drivers/)</Label>
                      <select
                        id="wa-driver-pack"
                        className="flex h-9 w-full max-w-md rounded-md border border-input bg-background px-3 py-1 text-sm"
                        value={driverPack}
                        onChange={(e) => setDriverPack(e.target.value)}
                      >
                        <option value="">-- Không dùng gói offline --</option>
                        {catalog.drivers.map((d) => (
                          <option key={d.name} value={d.name}>
                            {d.name}
                          </option>
                        ))}
                      </select>
                    </div>
                  )}

                  <div className="flex items-center justify-between rounded-lg border border-border p-3">
                    <div>
                      <div className="text-sm font-medium">Tự sửa mạng LAN &amp; Firewall (Public → Private, mở Ping &amp; SMB 445)</div>
                      <div className="text-xs text-muted-foreground">
                        Khắc phục tình trạng máy trạm bị Windows Firewall chặn Ping/SMB trong phòng máy.
                      </div>
                    </div>
                    <Switch checked={lanFix} onCheckedChange={(v) => setLanFix(Boolean(v))} />
                  </div>
                </TabsContent>
              </Tabs>
            </CardContent>
          </Card>
        </TabsContent>

        {/* Sub-tab 2: LAN Scanner */}
        <TabsContent value="lanscan" className="space-y-4">
          <Card>
            <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div>
                <CardTitle className="text-base">Quét toàn mạng LAN &amp; Chẩn đoán Firewall</CardTitle>
                <CardDescription>
                  {lanScan?.subnet
                    ? `Subnet ${lanScan.subnet} · ${lanScan.online_count} online · ${lanScan.firewall_suspected_count} nghi chặn Firewall`
                    : "Quét toàn bộ dải mạng LAN để phát hiện máy đang bật, máy chặn Ping/SMB hoặc chưa cài Agent."}
                </CardDescription>
              </div>
              <div className="flex flex-wrap gap-2">
                <Button onClick={triggerLANScan} disabled={scanning || Boolean(lanScan?.scanning)}>
                  <Radar className={`mr-1.5 size-4 ${lanScan?.scanning ? "animate-spin" : ""}`} />
                  {lanScan?.scanning ? "Đang quét LAN..." : "Quét toàn mạng LAN"}
                </Button>
                <a
                  href="/lan/fix.cmd"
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
                <select
                  className="h-9 rounded-md border border-input bg-background px-3 text-sm"
                  value={lanFilter}
                  onChange={(e) => setLanFilter(e.target.value)}
                >
                  <option value="all">Tất cả trạng thái</option>
                  <option value="online">Đang Online</option>
                  <option value="firewall">Nghi chặn Firewall</option>
                  <option value="agent">Đã có WinAgent</option>
                </select>
              </div>

              {filteredHosts.length === 0 ? (
                <div className="rounded-lg border border-dashed border-border py-10 text-center text-sm text-muted-foreground">
                  Chưa có dữ liệu quét — bấm <strong>Quét toàn mạng LAN</strong> để bắt đầu.
                </div>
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
                              {h.label || h.hostname || "--"}
                            </div>
                            <div className="font-mono text-[11px] text-muted-foreground">
                              {h.mac || "--"}
                            </div>
                          </td>
                          <td className="py-2 pr-3 font-mono text-xs">
                            {h.ping_ms != null ? `${h.ping_ms} ms` : "--"}
                          </td>
                          <td className="py-2 pr-3">
                            <Badge variant={h.smb_open ? "default" : "outline"} className="text-[11px]">
                              {h.smb_open ? "Mở" : "Đóng"}
                            </Badge>
                          </td>
                          <td className="py-2 pr-3">
                            <div className="flex flex-wrap gap-1">
                              {h.is_server && <Badge>Server</Badge>}
                              {h.win_agent_online && <Badge variant="default">WinAgent</Badge>}
                              {h.status === "firewall_suspected" && (
                                <Badge variant="destructive">Nghi chặn Firewall</Badge>
                              )}
                              {!h.is_server &&
                                !h.win_agent_online &&
                                h.status !== "firewall_suspected" && (
                                  <Badge variant="secondary">{h.status || (h.online ? "Online" : "Offline")}</Badge>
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
        </TabsContent>

        {/* Sub-tab 3: Bootstrap Scripts */}
        <TabsContent value="scripts" className="space-y-4">
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <ShieldCheck className="size-4" />
                  Cài Agent + Tự sửa LAN (Khuyên dùng)
                </CardTitle>
                <CardDescription>
                  Chạy 1 lần với quyền Administrator: tự động chuyển mạng Public → Private, mở Ping &amp; SMB 445, tải và cài LAN Deploy Windows Service.
                </CardDescription>
              </CardHeader>
              <CardContent>
                <a
                  href="/win/install-agent.cmd"
                  download
                  className="inline-flex h-9 items-center justify-center gap-2 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground hover:bg-primary/90"
                >
                  <Download className="size-4" />
                  Tải lan-deploy-install-agent.cmd
                </a>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <Wrench className="size-4" />
                  Chỉ sửa mạng LAN &amp; Firewall
                </CardTitle>
                <CardDescription>
                  Chẩn đoán 4 bước trước/sau khi sửa, xuất báo cáo chi tiết ra file text mà không cài thêm Service.
                </CardDescription>
              </CardHeader>
              <CardContent>
                <a
                  href="/lan/fix.cmd"
                  download
                  className="inline-flex h-9 items-center justify-center gap-2 rounded-md border border-border px-4 text-sm font-medium hover:bg-accent"
                >
                  <Download className="size-4" />
                  Tải lan-deploy-fix-lan.cmd
                </a>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">Chạy Post-Install 1 lần (One-shot)</CardTitle>
                <CardDescription>
                  Tải và chạy ngay các tác vụ Post-Install đã cấu hình trên Server mà không cài Service chạy nền.
                </CardDescription>
              </CardHeader>
              <CardContent>
                <a
                  href="/win/run.cmd"
                  download
                  className="inline-flex h-9 items-center justify-center gap-2 rounded-md border border-border px-4 text-sm font-medium hover:bg-accent"
                >
                  <Download className="size-4" />
                  Tải lan-deploy-run.cmd
                </a>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">Gỡ cài đặt Agent</CardTitle>
                <CardDescription>
                  Dừng Windows Service, gỡ sạch <code>LanDeployAgent</code> và xóa thư mục <code>C:\ProgramData\LanDeploy</code>.
                </CardDescription>
              </CardHeader>
              <CardContent>
                <a
                  href="/win/uninstall-agent.cmd"
                  download
                  className="inline-flex h-9 items-center justify-center gap-2 rounded-md border border-border px-4 text-sm font-medium hover:bg-accent"
                >
                  <Download className="size-4" />
                  Tải lan-deploy-uninstall-agent.cmd
                </a>
              </CardContent>
            </Card>
          </div>
        </TabsContent>
      </Tabs>

      {/* Agent Log Dialog */}
      <Dialog open={logModalOpen} onOpenChange={setLogModalOpen}>
        <DialogContent className="max-w-3xl">
          <DialogHeader>
            <DialogTitle>{logModalTitle}</DialogTitle>
            <DialogDescription>Nhật ký thực thi tác vụ &amp; UWF gần nhất từ Windows Agent.</DialogDescription>
          </DialogHeader>
          <pre className="max-h-[60vh] overflow-auto rounded-md border border-border bg-black/90 p-3 font-mono text-xs text-zinc-200 whitespace-pre-wrap">
            {logModalContent}
          </pre>
        </DialogContent>
      </Dialog>
    </div>
  );
}

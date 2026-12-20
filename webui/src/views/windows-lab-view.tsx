import { useMemo, useState } from "react";
import {
  Download,
  FileText,
  Flame,
  FolderDown,
  Import,
  MonitorCheck,
  Play,
  Radar,
  Snowflake,
  Terminal,
  Trash2,
  Upload,
} from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Checkbox,
  Input,
  Label,
  Progress,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  Separator,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Textarea,
  toast,
} from "@/index";
import { BuiltinTaskPicker } from "@/components/builtin-task-picker";
import { EmptyState } from "@/components/empty-state";
import { LogViewerDialog } from "@/components/log-viewer-dialog";
import { ScriptDownloadGrid } from "@/components/script-download-grid";
import { SwitchField } from "@/components/switch-field";
import { WingetAppPicker } from "@/components/winget-app-picker";
import { getUWFBadge } from "@/lib/api";
import {
  runServerAction,
  serverClient,
  type WinAgentAction,
} from "@/lib/server-client";
import { LANScanTab } from "@/views/windows/lan-scan-tab";
import { UploadsTab } from "@/views/windows/uploads-tab";
import type {
  ServerSnapshot,
  WinAgentCustomSelection,
} from "@/types/api";

interface WindowsLabViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  onRefreshSnapshot: () => void;
}

export function WindowsLabView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  onRefreshSnapshot,
}: WindowsLabViewProps) {
  const agents = snapshot.win_agents ?? [];
  const catalog = snapshot.post_install;

  const [selectedIDs, setSelectedIDs] = useState<string[]>([]);
  const [dispatching, setDispatching] = useState(false);

  const [pickerTab, setPickerTab] = useState("apps");
  const [selWinget, setSelWinget] = useState<string[]>([]);
  const [customWinget, setCustomWinget] = useState("");
  const [selScripts, setSelScripts] = useState<string[]>([]);
  const [includeOffice365, setIncludeOffice365] = useState(false);
  const [selUtilities, setSelUtilities] = useState<string[]>([]);
  const [onlineDrivers, setOnlineDrivers] = useState(false);
  const [driverPack, setDriverPack] = useState("");
  const [lanFix, setLanFix] = useState(false);
  const [inlineShell, setInlineShell] = useState<"powershell" | "cmd">("powershell");
  const [inlineScript, setInlineScript] = useState("");
  const [collectPaths, setCollectPaths] = useState("");
  const [collectLabel, setCollectLabel] = useState("");
  const [collectMaxMB, setCollectMaxMB] = useState("256");

  const [logModalOpen, setLogModalOpen] = useState(false);
  const [logModalTitle, setLogModalTitle] = useState("");
  const [logModalContent, setLogModalContent] = useState("");

  const onlineAgentIDs = useMemo(
    () => agents.filter((a) => a.state === "online").map((a) => a.id),
    [agents]
  );
  const onlineCount =
    snapshot.win_agent?.online_count ??
    agents.filter((a) => a.state !== "offline").length;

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

  async function handleRunInlineScript() {
    if (effectiveSelected.length === 0) {
      toast.error("Vui lòng chọn ít nhất 1 máy Windows Online.");
      return;
    }
    if (!inlineScript.trim()) {
      toast.error("Vui lòng nhập nội dung script cần thực thi.");
      return;
    }
    setDispatching(true);
    try {
      const res = await serverClient.dispatchWinAgents(
        effectiveSelected,
        "run_script",
        undefined,
        { shell: inlineShell, content: inlineScript }
      );
      if (res.dispatched > 0) {
        toast.success(
          `Đã gửi script ${inlineShell.toUpperCase()} xuống ${res.dispatched} máy — bấm "Xem log" trên từng máy để xem kết quả.`
        );
      } else {
        toast.warning("Không có máy nào nhận lệnh (máy bận hoặc ngoại tuyến).");
      }
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Gửi script thất bại.");
    } finally {
      setDispatching(false);
    }
  }

  async function handleCollectFiles() {
    if (effectiveSelected.length === 0) {
      toast.error("Vui lòng chọn ít nhất 1 máy Windows Online.");
      return;
    }
    const paths = collectPaths
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (paths.length === 0) {
      toast.error("Vui lòng nhập ít nhất 1 đường dẫn file hoặc thư mục cần thu.");
      return;
    }
    const parsedMax = parseInt(collectMaxMB, 10);
    const maxSizeMB = Number.isFinite(parsedMax) && parsedMax > 0 ? parsedMax : 256;
    setDispatching(true);
    try {
      const res = await serverClient.dispatchWinAgents(
        effectiveSelected,
        "collect_files",
        undefined,
        undefined,
        {
          paths,
          label: collectLabel.trim() || undefined,
          max_size_mb: maxSizeMB,
        }
      );
      if (res.dispatched > 0) {
        toast.success(
          `Đã gửi lệnh thu file tới ${res.dispatched} máy — chuyển sang tab "File đã nhận" để tải về.`
        );
      } else {
        toast.warning("Không có máy nào nhận lệnh (máy bận hoặc ngoại tuyến).");
      }
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Gửi lệnh thu file thất bại.");
    } finally {
      setDispatching(false);
    }
  }

  async function dispatchAction(agentIDs: string[], action: WinAgentAction) {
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

    let selection: WinAgentCustomSelection | undefined;
    if (action === "run_manifest") {
      selection = buildSelection();
      const hasAny =
        (selection.winget_packages?.length || 0) > 0 ||
        (selection.scripts?.length || 0) > 0 ||
        selection.include_office365 ||
        (selection.builtin_tasks?.length || 0) > 0 ||
        selection.online_drivers ||
        Boolean(selection.driver_pack) ||
        selection.lan_fix;
      if (!hasAny) {
        toast.error("Hãy chọn ít nhất 1 mục trong Bộ chọn tác vụ trước khi đẩy xuống máy");
        return;
      }
    }

    setDispatching(true);
    await runServerAction(() => serverClient.dispatchWinAgents(agentIDs, action, selection), {
      successMessage: (res) => {
        if (res.dispatched > 0 && res.skipped && res.skipped.length > 0) {
          return `Đã gửi lệnh tới ${res.dispatched} máy (bỏ qua ${res.skipped.length}: ${res.skipped.join("; ")})`;
        }
        if (res.dispatched === 0 && res.skipped && res.skipped.length > 0) {
          return "";
        }
        return `Đã gửi lệnh "${action}" tới ${res.dispatched} máy Windows`;
      },
      errorMessage: "Không thể gửi lệnh",
      onSuccess: (res) => {
        if (res.dispatched === 0 && res.skipped && res.skipped.length > 0) {
          toast.warning(`Không gửi được lệnh: ${res.skipped.join("; ")}`);
        }
        onRefreshSnapshot();
      },
      onFinally: () => setDispatching(false),
    });
  }

  async function openAgentLog(id: string, name: string) {
    setLogModalTitle(`Nhật ký Agent — ${name}`);
    setLogModalContent("Đang tải nhật ký...");
    setLogModalOpen(true);
    try {
      setLogModalContent(await serverClient.fetchWinAgentLogs(id));
    } catch (err) {
      setLogModalContent(`Lỗi tải log: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  const tabValue = ["online", "lanscan", "uploads", "scripts"].includes(activeSubtab)
    ? activeSubtab
    : "online";

  return (
    <div className="space-y-4">
      <Tabs value={tabValue} onValueChange={onSubtabChange} className="space-y-4">
        <TabsList>
          <TabsTrigger value="online">
            <MonitorCheck className="mr-1.5 size-4" />
            Máy đang Online ({onlineCount})
          </TabsTrigger>
          <TabsTrigger value="lanscan">
            <Radar className="mr-1.5 size-4" />
            Quét mạng LAN
          </TabsTrigger>
          <TabsTrigger value="uploads">
            <Upload className="mr-1.5 size-4" />
            File đã nhận
          </TabsTrigger>
          <TabsTrigger value="scripts">
            <Download className="mr-1.5 size-4" />
            Bộ cài Agent
          </TabsTrigger>
        </TabsList>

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
                  onClick={() => dispatchAction(effectiveSelected, "run_manifest")}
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
                <EmptyState>
                  Chưa có máy Windows nào kết nối. Chuyển sang tab <strong>Bộ cài Agent</strong> để tải file <code>lan-deploy-install-agent.cmd</code> chạy trên máy trạm.
                </EmptyState>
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
                        <th className="py-2 pr-3">Hệ điều hành, UWF</th>
                        <th className="py-2 pr-3">Trạng thái</th>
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
                                    a.state === "busy"
                                      ? "default"
                                      : a.last_error
                                        ? "destructive"
                                        : "outline"
                                  }
                                >
                                  {a.state === "busy"
                                    ? "Đang chạy"
                                    : a.state === "online"
                                      ? "Sẵn sàng"
                                      : a.state === "uninstalling"
                                        ? "Đang gỡ"
                                        : "Offline"}
                                </Badge>
                              </div>
                              {a.current_step && (
                                <div className="mt-1 max-w-lg break-words whitespace-pre-wrap text-xs text-muted-foreground">
                                  {a.current_step}
                                </div>
                              )}
                              {a.state === "busy" && (
                                <Progress
                                  value={Math.round(a.progress_percent || 0)}
                                  className="mt-1.5 h-1.5 w-40"
                                />
                              )}
                              {a.last_error && (
                                <div
                                  title={a.last_error}
                                  className="mt-1 max-w-md break-words text-xs text-destructive"
                                >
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
                    Ứng dụng, Office, Scripts ({selWinget.length + selScripts.length + (includeOffice365 ? 1 : 0)})
                  </TabsTrigger>
                  <TabsTrigger value="utilities">
                    Tiện ích Windows ({selUtilities.length})
                  </TabsTrigger>
                  <TabsTrigger value="drivers">
                    Drivers, Sửa mạng LAN ({(onlineDrivers ? 1 : 0) + (driverPack ? 1 : 0) + (lanFix ? 1 : 0)})
                  </TabsTrigger>
                  <TabsTrigger value="script">
                    <Terminal className="mr-1.5 size-3.5" />
                    Chạy Script nhanh
                  </TabsTrigger>
                  <TabsTrigger value="collect">
                    <FolderDown className="mr-1.5 size-3.5" />
                    Thu file từ máy
                  </TabsTrigger>
                </TabsList>

                <TabsContent value="apps" className="space-y-4">
                  <WingetAppPicker
                    label="Ứng dụng cài nhanh (Winget-Lite Direct HTTPS)"
                    presets={catalog?.winget_presets ?? []}
                    selected={selWinget}
                    onToggle={(id) => toggleItem(selWinget, setSelWinget, id)}
                    customValue={customWinget}
                    onCustomChange={setCustomWinget}
                    customPlaceholder="Thêm Winget Package ID khác (cách nhau dấu phẩy, VD: Git.Git, Python.Python.3.12)"
                  />

                  <Separator />

                  <SwitchField
                    title="Cài đặt Microsoft Office 365 / Office Suite (LAN ODT)"
                    description="Dùng bộ cài đã tải sẵn ở phần cấu hình Office 365 trên Server."
                    checked={includeOffice365}
                    onCheckedChange={setIncludeOffice365}
                  />

                  {(catalog?.scripts?.length || 0) > 0 && (
                    <>
                      <Separator />
                      <div className="space-y-2">
                        <Label>Scripts tùy chỉnh trong custom/postinstall/scripts/</Label>
                        <div className="flex flex-wrap gap-x-4 gap-y-1">
                          {(catalog?.scripts ?? []).map((s) => (
                            <label
                              key={s.name}
                              className={`flex cursor-pointer items-center gap-2 px-2 py-1 font-mono text-xs transition-colors hover:bg-muted/50 ${selScripts.includes(s.name) ? "bg-muted/40 text-foreground" : ""}`}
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
                    </>
                  )}
                </TabsContent>

                <TabsContent value="utilities" className="space-y-4">
                  <BuiltinTaskPicker
                    tasks={catalog?.builtin_tasks ?? []}
                    selected={selUtilities}
                    onToggle={(id) => toggleItem(selUtilities, setSelUtilities, id)}
                  />
                </TabsContent>

                <TabsContent value="drivers" className="space-y-3">
                  <SwitchField
                    title="Tự động cài Driver thiếu qua Windows Update Online"
                    description="Quét thiết bị thiếu driver và cài trực tiếp từ Microsoft Update Catalog."
                    checked={onlineDrivers}
                    onCheckedChange={setOnlineDrivers}
                  />

                  {(catalog?.drivers?.length || 0) > 0 && (
                    <>
                      <Separator />
                      <div className="space-y-1.5">
                      <Label htmlFor="wa-driver-pack">Hoặc chọn gói Driver Offline (custom/postinstall/drivers/)</Label>
                      <Select
                        value={driverPack || "__none__"}
                        onValueChange={(v) => setDriverPack(!v || v === "__none__" ? "" : v)}
                      >
                        <SelectTrigger id="wa-driver-pack" className="max-w-md">
                          <SelectValue>
                            {driverPack || "-- Không dùng gói offline --"}
                          </SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="__none__">-- Không dùng gói offline --</SelectItem>
                          {(catalog?.drivers ?? []).map((d) => (
                            <SelectItem key={d.name} value={d.name}>
                              {d.name}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      </div>
                    </>
                  )}

                  <Separator />

                  <SwitchField
                    title="Tự sửa mạng LAN, Firewall (Public → Private, mở Ping, SMB 445)"
                    description="Khắc phục tình trạng máy trạm bị Windows Firewall chặn Ping/SMB trong phòng máy."
                    checked={lanFix}
                    onCheckedChange={setLanFix}
                  />
                </TabsContent>

                <TabsContent value="script" className="space-y-3">
                  <div className="flex flex-col gap-2 sm:flex-row sm:items-end sm:justify-between">
                    <div className="space-y-1.5">
                      <Label htmlFor="wa-inline-shell">Trình thực thi (chạy dưới quyền SYSTEM)</Label>
                      <Select
                        value={inlineShell}
                        onValueChange={(v) => setInlineShell(v === "cmd" ? "cmd" : "powershell")}
                      >
                        <SelectTrigger id="wa-inline-shell" className="w-56">
                          <SelectValue>
                            {inlineShell === "cmd" ? "Command Prompt (.cmd)" : "PowerShell (.ps1)"}
                          </SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="powershell">PowerShell (.ps1)</SelectItem>
                          <SelectItem value="cmd">Command Prompt (.cmd)</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>
                    <Button
                      size="sm"
                      disabled={dispatching || effectiveSelected.length === 0 || !inlineScript.trim()}
                      onClick={handleRunInlineScript}
                    >
                      <Play className="mr-1.5 size-3.5" />
                      Chạy Script trên {effectiveSelected.length} máy đã chọn
                    </Button>
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="wa-inline-script">Nội dung Script (tối đa 64 KiB)</Label>
                    <Textarea
                      id="wa-inline-script"
                      rows={8}
                      className="font-mono text-xs"
                      placeholder={
                        inlineShell === "cmd"
                          ? "@echo off\nipconfig /all"
                          : "whoami\nGet-PSDrive C"
                      }
                      value={inlineScript}
                      onChange={(e) => setInlineScript(e.target.value)}
                    />
                    <p className="text-xs text-muted-foreground">
                      Toàn bộ stdout/stderr sẽ tự động gửi về Server sau khi chạy xong — bấm{" "}
                      <strong>Xem log</strong> ở bảng máy phía trên để đọc kết quả.
                    </p>
                  </div>
                </TabsContent>

                <TabsContent value="collect" className="space-y-3">
                  <div className="flex flex-col gap-2 sm:flex-row sm:items-end sm:justify-between">
                    <div className="grid flex-1 grid-cols-1 gap-2 sm:grid-cols-2">
                      <div className="space-y-1.5">
                        <Label htmlFor="wa-collect-label">Nhãn / Ca thi / Môn học (tuỳ chọn)</Label>
                        <Input
                          id="wa-collect-label"
                          placeholder="VD: CaThi-1, KiemTra-15p"
                          value={collectLabel}
                          onChange={(e) => setCollectLabel(e.target.value)}
                        />
                      </div>
                      <div className="space-y-1.5">
                        <Label htmlFor="wa-collect-maxmb">Giới hạn dung lượng mỗi máy (MB)</Label>
                        <Input
                          id="wa-collect-maxmb"
                          type="number"
                          min={1}
                          max={2048}
                          value={collectMaxMB}
                          onChange={(e) => setCollectMaxMB(e.target.value)}
                        />
                      </div>
                    </div>
                    <Button
                      size="sm"
                      disabled={dispatching || effectiveSelected.length === 0 || !collectPaths.trim()}
                      onClick={handleCollectFiles}
                    >
                      <FolderDown className="mr-1.5 size-3.5" />
                      Thu file từ {effectiveSelected.length} máy đã chọn
                    </Button>
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-xs text-muted-foreground">Mẫu nhanh:</span>
                    {[
                      { label: "Desktop tất cả user", path: "C:\\Users\\*\\Desktop\\*" },
                      { label: "Documents tất cả user", path: "C:\\Users\\*\\Documents\\*" },
                      { label: "Log Windows Panther", path: "C:\\Windows\\Panther\\*.log" },
                      { label: "Log LanDeploy", path: "C:\\ProgramData\\LanDeploy\\*.log" },
                    ].map((preset) => (
                      <Button
                        key={preset.label}
                        type="button"
                        size="sm"
                        variant="outline"
                        className="h-7 px-2 text-xs"
                        onClick={() =>
                          setCollectPaths((prev) =>
                            prev.trim() ? `${prev.trim()}\n${preset.path}` : preset.path
                          )
                        }
                      >
                        + {preset.label}
                      </Button>
                    ))}
                  </div>

                  <div className="space-y-1.5">
                    <Label htmlFor="wa-collect-paths">
                      Đường dẫn file, thư mục hoặc wildcard (mỗi dòng 1 đường dẫn)
                    </Label>
                    <Textarea
                      id="wa-collect-paths"
                      rows={5}
                      className="font-mono text-xs"
                      placeholder={"C:\\Users\\*\\Desktop\\BaiThi\\*\nC:\\Logs\\*.log"}
                      value={collectPaths}
                      onChange={(e) => setCollectPaths(e.target.value)}
                    />
                    <p className="text-xs text-muted-foreground">
                      Nếu khớp nhiều file hoặc thư mục, Agent sẽ tự nén thành 1 tệp <code>.zip</code> rồi đẩy về Server. Mở tab{" "}
                      <button
                        type="button"
                        className="underline hover:text-foreground"
                        onClick={() => onSubtabChange("uploads")}
                      >
                        File đã nhận
                      </button>{" "}
                      để xem và tải về.
                    </p>
                  </div>
                </TabsContent>
              </Tabs>
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value="lanscan" className="space-y-4">
          <LANScanTab
            lanScan={snapshot.lan_scan}
            onRefreshSnapshot={onRefreshSnapshot}
          />
        </TabsContent>

        <TabsContent value="uploads" className="space-y-4">
          <UploadsTab
            serverIP={snapshot.server_ip}
            httpPort={snapshot.http_port}
          />
        </TabsContent>

        <TabsContent value="scripts" className="space-y-4">
          <ScriptDownloadGrid variant="cards" winAgentInfo={snapshot.win_agent} lanFixURL={snapshot.lan_scan?.fix_cmd_url} />
        </TabsContent>
      </Tabs>

      <LogViewerDialog
        open={logModalOpen}
        onOpenChange={setLogModalOpen}
        title={logModalTitle}
        description="Nhật ký thực thi tác vụ, UWF gần nhất từ Windows Agent."
        content={logModalContent}
      />
    </div>
  );
}

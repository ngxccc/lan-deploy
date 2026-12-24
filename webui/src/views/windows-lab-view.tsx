import { useCallback, useMemo, useState } from "react";
import { Download, MonitorCheck, Radar, Upload } from "lucide-react";
import { Tabs, TabsContent, TabsList, TabsTrigger, toast } from "@/index";
import { LogViewerDialog } from "@/components/log-viewer-dialog";
import { ScriptDownloadGrid } from "@/components/script-download-grid";
import { getOnlineWinCount } from "@/lib/api";
import { runServerAction, serverClient, type WinAgentAction } from "@/lib/server-client";
import type { ServerSnapshot, WinAgentCustomSelection } from "@/types/api";
import {
  AgentTaskPickerCard,
  type AgentTaskPickerState,
} from "@/views/windows/agent-task-picker-card";
import { LANScanTab } from "@/views/windows/lan-scan-tab";
import { OnlineAgentsCard } from "@/views/windows/online-agents-card";
import { UploadsTab } from "@/views/windows/uploads-tab";

interface WindowsLabViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  onRefreshSnapshot: () => void;
}

const CONFIRM_MESSAGES: Partial<Record<WinAgentAction, (count: number) => string>> = {
  uwf_freeze: (n) =>
    `Bật đóng băng ổ C: (UWF) trên ${n} máy đã chọn? Các máy hỗ trợ (Enterprise/LTSC) sẽ tự động khởi động lại.`,
  uwf_unfreeze: (n) =>
    `Mở băng (tắt UWF) trên ${n} máy đã chọn? Các máy sẽ khởi động lại để lưu thay đổi.`,
  uninstall: (n) => `Gỡ cài đặt LAN Deploy Agent trên ${n} máy đã chọn?`,
};

const INITIAL_PICKER_STATE: AgentTaskPickerState = {
  selWinget: [],
  customWinget: "",
  selScripts: [],
  includeOffice365: false,
  selUtilities: [],
  onlineDrivers: false,
  driverPack: "",
  lanFix: false,
};

export function WindowsLabView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  onRefreshSnapshot,
}: WindowsLabViewProps) {
  const agents = snapshot.win_agents ?? [];
  const [selectedIDs, setSelectedIDs] = useState<string[]>([]);
  const [dispatching, setDispatching] = useState(false);
  const [pickerState, setPickerState] = useState<AgentTaskPickerState>(INITIAL_PICKER_STATE);
  const [logModalOpen, setLogModalOpen] = useState(false);
  const [logModalTitle, setLogModalTitle] = useState("");
  const [logModalContent, setLogModalContent] = useState("");

  const onlineAgentIDs = useMemo(
    () => agents.filter((a) => a.state === "online").map((a) => a.id),
    [agents]
  );
  const onlineCount = getOnlineWinCount(snapshot);
  const agentIDSet = useMemo(() => new Set(agents.map((a) => a.id)), [agents]);
  const effectiveSelected = useMemo(
    () => selectedIDs.filter((id) => agentIDSet.has(id)),
    [selectedIDs, agentIDSet]
  );

  const toggleAgent = useCallback((id: string) => {
    setSelectedIDs((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  }, []);

  function toggleAllOnline() {
    if (effectiveSelected.length === onlineAgentIDs.length && onlineAgentIDs.length > 0) {
      setSelectedIDs([]);
    } else {
      setSelectedIDs(onlineAgentIDs);
    }
  }

  function loadFromPostInstallTemplate() {
    const pi = snapshot.config.post_install;
    if (!pi) return;
    setPickerState((prev) => ({
      ...prev,
      selWinget: [...(pi.winget_packages ?? [])],
      selScripts: [...(pi.scripts ?? [])],
      includeOffice365: Boolean(pi.office365?.enabled),
      selUtilities: [...(pi.builtin_tasks ?? [])],
      onlineDrivers: Boolean(pi.online_drivers),
      driverPack: pi.driver_pack || "",
    }));
    toast.success("Đã nạp sẵn danh sách tác vụ từ mẫu Post-Install");
  }

  function buildSelection(): WinAgentCustomSelection {
    const extraWinget = pickerState.customWinget
      .split(/[\s,;]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    return {
      winget_packages: Array.from(new Set([...pickerState.selWinget, ...extraWinget])),
      scripts: pickerState.selScripts,
      include_office365: pickerState.includeOffice365,
      builtin_tasks: pickerState.selUtilities,
      online_drivers: pickerState.onlineDrivers,
      driver_pack: pickerState.driverPack || undefined,
      lan_fix: pickerState.lanFix,
    };
  }

  async function handleRunInlineScript(shell: "powershell" | "cmd", content: string) {
    if (effectiveSelected.length === 0) {
      toast.error("Vui lòng chọn ít nhất 1 máy Windows Online.");
      return;
    }
    if (!content.trim()) {
      toast.error("Vui lòng nhập nội dung script cần thực thi.");
      return;
    }
    setDispatching(true);
    await runServerAction(
      () => serverClient.dispatchWinAgents(effectiveSelected, "run_script", undefined, { shell, content }),
      {
        warningMessage: (res) =>
          res.dispatched === 0 ? "Không có máy nào nhận lệnh (máy bận hoặc ngoại tuyến)." : undefined,
        successMessage: (res) =>
          `Đã gửi script ${shell.toUpperCase()} xuống ${res.dispatched} máy — bấm "Xem log" trên từng máy để xem kết quả.`,
        errorMessage: "Gửi script thất bại.",
        onSuccess: onRefreshSnapshot,
        onFinally: () => setDispatching(false),
      }
    );
  }

  async function handleCollectFiles(pathsRaw: string, label: string, maxMB: string) {
    if (effectiveSelected.length === 0) {
      toast.error("Vui lòng chọn ít nhất 1 máy Windows Online.");
      return;
    }
    const paths = pathsRaw
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (paths.length === 0) {
      toast.error("Vui lòng nhập ít nhất 1 đường dẫn file hoặc thư mục cần thu.");
      return;
    }
    const parsedMax = parseInt(maxMB, 10);
    const maxSizeMB = Number.isFinite(parsedMax) && parsedMax > 0 ? parsedMax : 256;
    setDispatching(true);
    await runServerAction(
      () =>
        serverClient.dispatchWinAgents(effectiveSelected, "collect_files", undefined, undefined, {
          paths,
          label: label.trim() || undefined,
          max_size_mb: maxSizeMB,
        }),
      {
        warningMessage: (res) =>
          res.dispatched === 0 ? "Không có máy nào nhận lệnh (máy bận hoặc ngoại tuyến)." : undefined,
        successMessage: (res) =>
          `Đã gửi lệnh thu file tới ${res.dispatched} máy — chuyển sang tab "File đã nhận" để tải về.`,
        errorMessage: "Gửi lệnh thu file thất bại.",
        onSuccess: onRefreshSnapshot,
        onFinally: () => setDispatching(false),
      }
    );
  }

  async function dispatchAction(agentIDs: string[], action: WinAgentAction) {
    if (agentIDs.length === 0) {
      toast.error("Hãy chọn ít nhất 1 máy Windows Online");
      return;
    }
    const confirmPrompt = CONFIRM_MESSAGES[action];
    if (confirmPrompt && !window.confirm(confirmPrompt(agentIDs.length))) {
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
      warningMessage: (res) =>
        res.dispatched === 0 && res.skipped && res.skipped.length > 0
          ? `Không gửi được lệnh: ${res.skipped.join("; ")}`
          : undefined,
      successMessage: (res) => {
        if (res.dispatched > 0 && res.skipped && res.skipped.length > 0) {
          return `Đã gửi lệnh tới ${res.dispatched} máy (bỏ qua ${res.skipped.length}: ${res.skipped.join("; ")})`;
        }
        return `Đã gửi lệnh "${action}" tới ${res.dispatched} máy Windows`;
      },
      errorMessage: "Không thể gửi lệnh",
      onSuccess: onRefreshSnapshot,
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
          <OnlineAgentsCard
            agents={agents}
            onlineAgentIDs={onlineAgentIDs}
            effectiveSelected={effectiveSelected}
            dispatching={dispatching}
            onToggleAgent={toggleAgent}
            onToggleAllOnline={toggleAllOnline}
            onDispatchAction={dispatchAction}
            onOpenAgentLog={openAgentLog}
          />
          <AgentTaskPickerCard
            catalog={snapshot.post_install}
            state={pickerState}
            selectedCount={effectiveSelected.length}
            dispatching={dispatching}
            onPatchState={(patch) => setPickerState((prev) => ({ ...prev, ...patch }))}
            onLoadFromTemplate={loadFromPostInstallTemplate}
            onRunInlineScript={handleRunInlineScript}
            onCollectFiles={handleCollectFiles}
            onNavigateUploads={() => onSubtabChange("uploads")}
          />
        </TabsContent>

        <TabsContent value="lanscan" className="space-y-4">
          <LANScanTab lanScan={snapshot.lan_scan} onRefreshSnapshot={onRefreshSnapshot} />
        </TabsContent>

        <TabsContent value="uploads" className="space-y-4">
          <UploadsTab serverIP={snapshot.server_ip} httpPort={snapshot.http_port} />
        </TabsContent>

        <TabsContent value="scripts" className="space-y-4">
          <ScriptDownloadGrid
            variant="cards"
            winAgentInfo={snapshot.win_agent}
            lanFixURL={snapshot.lan_scan?.fix_cmd_url}
            office365Ready={Boolean(snapshot.office365?.ready)}
          />
        </TabsContent>
      </Tabs>

      <LogViewerDialog
        open={logModalOpen}
        onOpenChange={setLogModalOpen}
        title={logModalTitle}
        description="Toàn bộ đầu ra thực thi tác vụ từ LAN Deploy Windows Agent."
        content={logModalContent}
      />
    </div>
  );
}

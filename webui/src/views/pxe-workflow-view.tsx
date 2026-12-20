import { useState } from "react";
import { FolderArchive, Layers, Play, Save, Settings2 } from "lucide-react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  toast,
} from "@/index";
import { LogViewerDialog } from "@/components/log-viewer-dialog";
import { formatBytes, formatRAM } from "@/lib/api";
import {
  runServerAction,
  serverClient,
  type PXEClientAction,
} from "@/lib/server-client";
import { useBeforeUnload } from "@/lib/router";
import { useDraftConfig } from "@/lib/use-draft-config";
import type { ClientLayoutOverride, ClientStatus, DeployConfig, ServerSnapshot } from "@/types/api";
import type { StartCaptureRequest } from "@/types/api";
import { PXEConfigTab } from "@/views/pxe/config-tab";
import { PXEImagesTab } from "@/views/pxe/images-tab";
import { PXEPostInstallTab } from "@/views/pxe/postinstall-tab";
import { PXEQueueTab } from "@/views/pxe/queue-tab";

interface PXEWorkflowViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  onRefreshSnapshot: () => void;
}

export function PXEWorkflowView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  onRefreshSnapshot,
}: PXEWorkflowViewProps) {
  const clients = snapshot.clients ?? [];
  const images = snapshot.images ?? [];
  const plugins = snapshot.plugins ?? [];
  const isProxy = snapshot.dhcp_mode === "proxy";

  const {
    draft,
    dirty,
    setDirty,
    patchDraft,
    patchPostInstall,
    togglePostInstallItem,
    addCustomPartition,
    updateCustomPartition,
    removeCustomPartition,
    resetDraft,
  } = useDraftConfig(snapshot.config);

  const [saving, setSaving] = useState(false);
  const [smbPasswordInput, setSmbPasswordInput] = useState("");
  const [clearSmbPassword, setClearSmbPassword] = useState(false);
  const [wingetCustomText, setWingetCustomText] = useState("");
  const hasUnsavedChanges =
    dirty || smbPasswordInput.length > 0 || clearSmbPassword || wingetCustomText.trim().length > 0;
  useBeforeUnload(hasUnsavedChanges);

  const [selectedDisks, setSelectedDisks] = useState<Record<string, string>>({});
  const [hwClient, setHwClient] = useState<ClientStatus | null>(null);
  const [probingMulticast, setProbingMulticast] = useState(false);
  const [togglingMulticast, setTogglingMulticast] = useState(false);
  const [logModalOpen, setLogModalOpen] = useState(false);
  const [logModalTitle, setLogModalTitle] = useState("");
  const [logModalText, setLogModalText] = useState("");

  async function handleSaveConfig() {
    setSaving(true);
    const extraWinget = wingetCustomText
      .split(/[\s,;]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    const mergedWinget = Array.from(
      new Set([...(draft.post_install.winget_packages ?? []), ...extraWinget])
    );

    const payload: DeployConfig = {
      ...draft,
      auto_approve: isProxy ? false : draft.auto_approve,
      smb_password: smbPasswordInput || "",
      clear_smb_password: clearSmbPassword,
      post_install: {
        ...draft.post_install,
        winget_packages: mergedWinget,
      },
    };

    await runServerAction(() => serverClient.saveConfig(payload), {
      successMessage: "Đã lưu cấu hình triển khai vào config.json",
      errorMessage: "Lỗi lưu cấu hình",
      onSuccess: () => {
        setDirty(false);
        setSmbPasswordInput("");
        setClearSmbPassword(false);
        setWingetCustomText("");
        onRefreshSnapshot();
      },
      onFinally: () => setSaving(false),
    });
  }

  async function handleSetClientLayout(
    c: ClientStatus,
    override: ClientLayoutOverride | null
  ) {
    try {
      await serverClient.setClientLayout(c.id, override);
      toast.success(
        override
          ? `Đã lưu chia ổ riêng cho ${c.display_name || c.id}`
          : `Đã đưa ${c.display_name || c.id} về cấu hình chia ổ chung`
      );
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lưu chia ổ riêng thất bại");
      throw err;
    }
  }

  function handleApproveClient(
    c: ClientStatus,
    opts?: { force_unicast?: boolean; allow_removable_disk?: boolean }
  ) {
    const disk = selectedDisks[c.id] || c.target_disk || c.registration.disks?.[0]?.path || "";
    void runServerAction(() => serverClient.approveClient(c.id, disk, opts), {
      successMessage: opts?.force_unicast
        ? `Đã duyệt tách Unicast cho ${c.display_name || c.id}`
        : `Đã duyệt bung ảnh cho ${c.display_name || c.id}`,
      errorMessage: "Không thể duyệt máy",
      onSuccess: onRefreshSnapshot,
    });
  }

  function handleProbeAllNetwork() {
    void runServerAction(() => serverClient.probeAllNetwork(), {
      successMessage: (res) =>
        `Đã gửi lệnh đo tốc độ mạng tới ${res?.queued ?? 0} máy trạm`,
      errorMessage: "Lỗi đo mạng toàn phòng",
      onSuccess: onRefreshSnapshot,
    });
  }

  async function handleToggleMulticast(enabled: boolean) {
    setTogglingMulticast(true);
    const payload: DeployConfig = {
      ...snapshot.config,
      auto_approve: isProxy ? false : snapshot.config.auto_approve,
      multicast_enabled: enabled,
      smb_password: "",
      clear_smb_password: false,
    };
    await runServerAction(() => serverClient.saveConfig(payload), {
      successMessage: enabled
        ? "Đã bật chế độ phát sóng Multicast"
        : "Đã chuyển sang chế độ Unicast",
      errorMessage: "Không thể chuyển chế độ phát sóng",
      onSuccess: () => {
        if (dirty) {
          patchDraft({ multicast_enabled: enabled });
        }
        onRefreshSnapshot();
      },
      onFinally: () => setTogglingMulticast(false),
    });
  }

  function handleStartCapture(c: ClientStatus, req: StartCaptureRequest) {
    void runServerAction(() => serverClient.startClientCapture(c.id, req), {
      successMessage: `Đã gửi lệnh Capture ${req.output_name} cho ${c.display_name || c.id}`,
      errorMessage: "Không thể bắt đầu Capture",
      onSuccess: onRefreshSnapshot,
    });
  }

  function handleAutoShareCapturesSMB() {
    void runServerAction(() => serverClient.autoShareCapturesSMB(), {
      successMessage: (res) =>
        res.share_url
          ? `Đã tạo share ghi captures/: ${res.share_url}`
          : "Đã tạo SMB share captures/ có quyền ghi",
      errorMessage: "Lỗi tạo SMB share captures/",
      onSuccess: onRefreshSnapshot,
    });
  }

  function handleApproveAll() {
    const pendingCount = clients.filter((c) => c.state === "pending_approval" && c.registration.mode !== "capture").length;
    if (pendingCount === 0) {
      toast.info("Không có máy PXE nào đang chờ duyệt");
      return;
    }
    if (
      !window.confirm(
        `Duyệt bung ảnh hàng loạt cho ${pendingCount} máy đang chờ? Dữ liệu trên ổ đĩa đích sẽ bị ghi đè.`
      )
    ) {
      return;
    }
    void runServerAction(() => serverClient.approveAllClients(), {
      successMessage: (res) =>
        `Đã duyệt ${res?.approved ?? pendingCount} máy chờ`,
      errorMessage: "Lỗi duyệt tất cả",
      onSuccess: onRefreshSnapshot,
    });
  }

  function handleClientAction(c: ClientStatus, action: PXEClientAction) {
    const label =
      action === "reboot"
        ? "khởi động lại"
        : action === "shutdown"
          ? "tắt máy"
          : action;
    void runServerAction(() => serverClient.clientAction(c.id, action), {
      successMessage: `Đã gửi lệnh "${label}" tới ${c.display_name || c.id}`,
      errorMessage: `Lỗi ${label}`,
      onSuccess: onRefreshSnapshot,
    });
  }

  async function openClientLogs(c: ClientStatus) {
    setLogModalTitle(`Nhật ký bung ảnh — ${c.display_name || c.id}`);
    setLogModalText("Đang tải nhật ký...");
    setLogModalOpen(true);
    try {
      setLogModalText(await serverClient.fetchClientLogs(c.id));
    } catch (err) {
      setLogModalText(`Lỗi tải log: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  function handleAutoShareSMB() {
    void runServerAction(() => serverClient.autoShareSMB(), {
      successMessage: (res) =>
        res.share_url
          ? `Đã tự chia sẻ SMB: ${res.share_url}`
          : "Đã tự động chia sẻ SMB thư mục images/",
      errorMessage: "Lỗi tự chia sẻ SMB",
      onSuccess: (res) => {
        if (res.share_url) {
          patchDraft({
            smb_share_url: res.share_url,
            ...(res.username ? { smb_username: res.username } : {}),
          });
        }
        onRefreshSnapshot();
      },
    });
  }

  function handleDownloadOffice365() {
    void runServerAction(() => serverClient.downloadOffice365(), {
      successMessage: (res) =>
        res?.download_stage || "Đã bắt đầu tải bộ cài Office 365 (ODT) về Server...",
      errorMessage: "Lỗi tải Office 365",
      onSuccess: onRefreshSnapshot,
    });
  }

  async function handleMulticastAction(
    endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe",
    label: string
  ) {
    if (endpoint === "/api/multicast/probe") {
      setProbingMulticast(true);
      try {
        const report = await serverClient.probeMulticast();
        onRefreshSnapshot();
        const detail = report.summary || report.socket_error || label;
        switch (report.status) {
          case "good":
            toast.success(detail);
            break;
          case "degraded":
            toast.warning(detail);
            break;
          case "unsupported":
            toast.error(detail);
            break;
          default:
            toast.info(detail);
            break;
        }
      } catch (err) {
        toast.error(err instanceof Error ? err.message : "Lỗi đo Multicast");
      } finally {
        setProbingMulticast(false);
      }
      return;
    }

    void runServerAction(() => serverClient.multicastAction(endpoint), {
      successMessage: (res) => {
        if (endpoint === "/api/multicast/start" && typeof res?.clients === "number") {
          return `Đã phát sóng Multicast tới ${res.clients} máy`;
        }
        if (endpoint === "/api/multicast/cancel" && res?.cancelled === false) {
          return "Không có đợt Multicast nào đang chạy";
        }
        return label;
      },
      errorMessage: "Lỗi điều khiển Multicast",
      onSuccess: onRefreshSnapshot,
    });
  }

  const tabValue = ["queue", "config", "postinstall", "images"].includes(activeSubtab)
    ? activeSubtab
    : "queue";

  return (
    <div className="space-y-4">
      <Tabs value={tabValue} onValueChange={onSubtabChange} className="space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <TabsList>
            <TabsTrigger value="queue">
              <Play className="mr-1.5 size-4" />
              1. Hàng đợi ({clients.length})
            </TabsTrigger>
            <TabsTrigger value="config">
              <Settings2 className="mr-1.5 size-4" />
              2. Cấu hình bung ảnh
            </TabsTrigger>
            <TabsTrigger value="postinstall">
              <Layers className="mr-1.5 size-4" />
              3. Post-Install
            </TabsTrigger>
            <TabsTrigger value="images">
              <FolderArchive className="mr-1.5 size-4" />
              4. Kho ảnh ({images.length})
            </TabsTrigger>
          </TabsList>

          {hasUnsavedChanges && (
            <div className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-muted/40 px-2.5 py-1.5">
              <span className="text-xs font-medium text-foreground">
                Có thay đổi cấu hình chưa lưu
              </span>
              <Button
                variant="outline"
                size="sm"
                onClick={() => {
                  resetDraft();
                  setSmbPasswordInput("");
                  setClearSmbPassword(false);
                  setWingetCustomText("");
                }}
              >
                Hủy thay đổi
              </Button>
              <Button size="sm" onClick={handleSaveConfig} disabled={saving}>
                <Save className="mr-1.5 size-4" />
                {saving ? "Đang lưu..." : "Lưu cấu hình"}
              </Button>
            </div>
          )}
        </div>

        <TabsContent value="queue" className="space-y-4">
          <PXEQueueTab
            snapshot={snapshot}
            selectedDisks={selectedDisks}
            probingMulticast={probingMulticast}
            onSelectDisk={(id, path) =>
              setSelectedDisks((prev) => ({ ...prev, [id]: path }))
            }
            onApproveClient={handleApproveClient}
            onSetClientLayout={handleSetClientLayout}
            onStartCapture={handleStartCapture}
            onAutoShareCapturesSMB={handleAutoShareCapturesSMB}
            onApproveAll={handleApproveAll}
            onClientAction={handleClientAction}
            onInspectHardware={setHwClient}
            onOpenLogs={openClientLogs}
            togglingMulticast={togglingMulticast}
            onToggleMulticast={handleToggleMulticast}
            onMulticastAction={handleMulticastAction}
            onProbeAllNetwork={handleProbeAllNetwork}
          />
        </TabsContent>

        <TabsContent value="config" className="space-y-4">
          <PXEConfigTab
            draft={draft}
            images={images}
            isProxy={isProxy}
            serverIP={snapshot.server_ip}
            smbDetection={snapshot.smb_detection}
            saving={saving}
            smbPasswordInput={smbPasswordInput}
            clearSmbPassword={clearSmbPassword}
            onSmbPasswordChange={setSmbPasswordInput}
            onClearSmbPasswordChange={setClearSmbPassword}
            onPatchDraft={patchDraft}
            onAddPartition={addCustomPartition}
            onUpdatePartition={updateCustomPartition}
            onRemovePartition={removeCustomPartition}
            onAutoShareSMB={handleAutoShareSMB}
            onSave={handleSaveConfig}
          />
        </TabsContent>

        <TabsContent value="postinstall" className="space-y-4">
          <PXEPostInstallTab
            snapshot={snapshot}
            draft={draft}
            saving={saving}
            wingetCustomText={wingetCustomText}
            onWingetCustomChange={setWingetCustomText}
            onPatchPostInstall={patchPostInstall}
            onToggleItem={togglePostInstallItem}
            onDownloadOffice365={handleDownloadOffice365}
            onSave={handleSaveConfig}
          />
        </TabsContent>

        <TabsContent value="images" className="space-y-4">
          <PXEImagesTab
            images={images}
            plugins={plugins}
            winpeISOs={snapshot.winpe_isos ?? []}
            selectedImageName={draft.image_name}
            onRefresh={onRefreshSnapshot}
          />
        </TabsContent>
      </Tabs>

      <Dialog open={Boolean(hwClient)} onOpenChange={(o) => !o && setHwClient(null)}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>
              Thông số phần cứng — {hwClient?.display_name || hwClient?.id}
            </DialogTitle>
            <DialogDescription>
              {hwClient?.registration.model ||
                hwClient?.registration.board_name ||
                "Máy trạm PXE"}
            </DialogDescription>
          </DialogHeader>
          {hwClient && (
            <div className="space-y-3 text-sm">
              <div className="grid grid-cols-2 gap-x-4 gap-y-2 border-y border-border py-3 text-xs">
                <div><strong>IP:</strong> {hwClient.registration.ip}</div>
                <div><strong>MAC:</strong> {hwClient.registration.mac}</div>
                <div><strong>CPU:</strong> {hwClient.registration.cpu_model || "--"}</div>
                <div><strong>RAM:</strong> {formatRAM(hwClient.registration.ram_bytes)}</div>
                <div><strong>Firmware:</strong> {hwClient.registration.firmware}</div>
                <div><strong>NIC Link:</strong> {hwClient.registration.nic?.speed_mbps || "--"} Mbps</div>
              </div>
              <div className="space-y-1.5">
                <div className="text-xs font-semibold uppercase text-muted-foreground">
                  Ổ đĩa phát hiện
                </div>
                <div className="divide-y divide-border/60">
                  {(hwClient.registration.disks ?? []).map((d) => (
                    <div key={d.path} className="py-1.5 font-mono text-xs">
                      {d.path} · {formatBytes(d.size_bytes)} · {d.model || d.transport} ({d.part_table})
                    </div>
                  ))}
                </div>
              </div>
            </div>
          )}
        </DialogContent>
      </Dialog>

      <LogViewerDialog
        open={logModalOpen}
        onOpenChange={setLogModalOpen}
        title={logModalTitle}
        description="Nhật ký bung ảnh / Post-Install chi tiết."
        content={logModalText}
      />
    </div>
  );
}

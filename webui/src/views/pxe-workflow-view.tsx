import { useCallback, useState } from "react";
import { FolderArchive, Layers, Play, Save, Settings2 } from "lucide-react";
import { Button, Tabs, TabsContent, TabsList, TabsTrigger } from "@/index";
import { LogViewerDialog } from "@/components/log-viewer-dialog";
import { useBeforeUnload } from "@/lib/router";
import { useDraftConfig } from "@/lib/use-draft-config";
import type { ClientStatus, ServerSnapshot } from "@/types/api";
import { PXEConfigTab } from "@/views/pxe/config-tab";
import { HardwareDialog } from "@/views/pxe/hardware-dialog";
import { PXEImagesTab } from "@/views/pxe/images-tab";
import { PXEPostInstallTab } from "@/views/pxe/postinstall-tab";
import { PXEQueueTab } from "@/views/pxe/queue-tab";
import { usePXEActions } from "@/views/pxe/use-pxe-actions";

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
    resetDraft,
  } = useDraftConfig(snapshot.config);

  const [smbPasswordInput, setSmbPasswordInput] = useState("");
  const [clearSmbPassword, setClearSmbPassword] = useState(false);
  const [wingetCustomText, setWingetCustomText] = useState("");
  const [selectedDisks, setSelectedDisks] = useState<Record<string, string>>({});
  const [hwClient, setHwClient] = useState<ClientStatus | null>(null);

  const handleSelectDisk = useCallback((id: string, path: string) => {
    setSelectedDisks((prev) => ({ ...prev, [id]: path }));
  }, []);

  const clearPendingInputs = () => {
    setSmbPasswordInput("");
    setClearSmbPassword(false);
    setWingetCustomText("");
  };

  const hasUnsavedChanges =
    dirty || smbPasswordInput.length > 0 || clearSmbPassword || wingetCustomText.trim().length > 0;
  useBeforeUnload(hasUnsavedChanges);

  const actions = usePXEActions({
    snapshot,
    draft,
    dirty,
    isProxy,
    smbPasswordInput,
    clearSmbPassword,
    wingetCustomText,
    selectedDisks,
    setDirty,
    patchDraft,
    clearPendingInputs,
    onRefreshSnapshot,
  });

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
                  clearPendingInputs();
                }}
              >
                Hủy thay đổi
              </Button>
              <Button size="sm" onClick={actions.handleSaveConfig} disabled={actions.saving}>
                <Save className="mr-1.5 size-4" />
                {actions.saving ? "Đang lưu..." : "Lưu cấu hình"}
              </Button>
            </div>
          )}
        </div>

        <TabsContent value="queue" className="space-y-4">
          <PXEQueueTab
            snapshot={snapshot}
            selectedDisks={selectedDisks}
            probingMulticast={actions.probingMulticast}
            togglingMulticast={actions.togglingMulticast}
            onSelectDisk={handleSelectDisk}
            onApproveClient={actions.handleApproveClient}
            onSetClientLayout={actions.handleSetClientLayout}
            onStartCapture={actions.handleStartCapture}
            onAutoShareCapturesSMB={actions.handleAutoShareCapturesSMB}
            onApproveAll={actions.handleApproveAll}
            onClientAction={actions.handleClientAction}
            onInspectHardware={setHwClient}
            onOpenLogs={actions.openClientLogs}
            onToggleMulticast={actions.handleToggleMulticast}
            onMulticastAction={actions.handleMulticastAction}
            onProbeAllNetwork={actions.handleProbeAllNetwork}
          />
        </TabsContent>

        <TabsContent value="config" className="space-y-4">
          <PXEConfigTab
            draft={draft}
            images={images}
            isProxy={isProxy}
            serverIP={snapshot.server_ip}
            smbDetection={snapshot.smb_detection}
            saving={actions.saving}
            smbPasswordInput={smbPasswordInput}
            clearSmbPassword={clearSmbPassword}
            onSmbPasswordChange={setSmbPasswordInput}
            onClearSmbPasswordChange={setClearSmbPassword}
            onPatchDraft={patchDraft}
            onAutoShareSMB={actions.handleAutoShareSMB}
            onSave={actions.handleSaveConfig}
          />
        </TabsContent>

        <TabsContent value="postinstall" className="space-y-4">
          <PXEPostInstallTab
            snapshot={snapshot}
            draft={draft}
            saving={actions.saving}
            wingetCustomText={wingetCustomText}
            onWingetCustomChange={setWingetCustomText}
            onPatchPostInstall={patchPostInstall}
            onToggleItem={togglePostInstallItem}
            onDownloadOffice365={actions.handleDownloadOffice365}
            onSave={actions.handleSaveConfig}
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

      <HardwareDialog client={hwClient} onClose={() => setHwClient(null)} />

      <LogViewerDialog
        open={actions.logModalOpen}
        onOpenChange={actions.setLogModalOpen}
        title={actions.logModalTitle}
        description="Nhật ký bung ảnh / Post-Install chi tiết."
        content={actions.logModalText}
      />
    </div>
  );
}

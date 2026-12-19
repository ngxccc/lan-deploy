import { Download, Save } from "lucide-react";
import {
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Label,
  Separator,
  Switch,
} from "@/index";
import { BuiltinTaskPicker } from "@/components/builtin-task-picker";
import { SwitchField } from "@/components/switch-field";
import { WingetAppPicker } from "@/components/winget-app-picker";
import { formatBytes } from "@/lib/api";
import type { DeployConfig, ServerSnapshot } from "@/types/api";

interface PXEPostInstallTabProps {
  snapshot: ServerSnapshot;
  draft: DeployConfig;
  saving: boolean;
  wingetCustomText: string;
  onWingetCustomChange: (value: string) => void;
  onPatchPostInstall: (patch: Partial<DeployConfig["post_install"]>) => void;
  onToggleItem: (field: "winget_packages" | "builtin_tasks" | "scripts", val: string) => void;
  onDownloadOffice365: () => void;
  onSave: () => void;
}

export function PXEPostInstallTab({
  snapshot,
  draft,
  saving,
  wingetCustomText,
  onWingetCustomChange,
  onPatchPostInstall,
  onToggleItem,
  onDownloadOffice365,
  onSave,
}: PXEPostInstallTabProps) {
  const catalog = snapshot.post_install;

  return (
    <Card>
      <CardHeader>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <CardTitle className="text-base">
              Tác vụ tự chạy sau khi bung Windows (Post-Install)
            </CardTitle>
            <CardDescription>
              Các mục chọn ở đây sẽ tự động chạy trong lần khởi động đầu tiên sau khi bung ảnh PXE (và có thể nạp lại bên tab Phòng máy Windows).
            </CardDescription>
          </div>
          <div className="flex items-center gap-2">
            <Label htmlFor="pi-enable-switch" className="text-sm">
              Bật Post-Install
            </Label>
            <Switch
              id="pi-enable-switch"
              checked={Boolean(draft.post_install.enabled)}
              onCheckedChange={(v) => onPatchPostInstall({ enabled: Boolean(v) })}
            />
          </div>
        </div>
      </CardHeader>
      <CardContent className="space-y-5">
        <div className="grid grid-cols-1 gap-x-6 gap-y-1 md:grid-cols-3">
          <SwitchField
            title="Tự cài LAN Deploy WinAgent"
            checked={Boolean(draft.post_install.install_win_agent)}
            onCheckedChange={(v) => onPatchPostInstall({ install_win_agent: v })}
          />
          <SwitchField
            title="Tự cài Driver thiếu Online"
            checked={Boolean(draft.post_install.online_drivers)}
            onCheckedChange={(v) => onPatchPostInstall({ online_drivers: v })}
          />
          <SwitchField
            title="Khởi động lại sau khi xong"
            checked={Boolean(draft.post_install.reboot_after)}
            onCheckedChange={(v) => onPatchPostInstall({ reboot_after: v })}
          />
        </div>

        <Separator />

        <SwitchField
          title="Cài Microsoft Office 365 / Suite qua LAN (ODT)"
          description={
            snapshot.office365?.ready
              ? `Bộ cài sẵn sàng (${formatBytes(snapshot.office365.total_bytes)}, ${snapshot.office365.file_count} tệp)`
              : snapshot.office365?.downloading
                ? `Đang tải: ${snapshot.office365.download_stage || "..."}`
                : snapshot.office365?.download_error
                  ? `Lỗi tải Office: ${snapshot.office365.download_error}`
                  : "Chưa tải bộ cài Office về Server"
          }
          checked={Boolean(draft.post_install.office365?.enabled)}
          onCheckedChange={(v) =>
            onPatchPostInstall({
              office365: {
                ...(draft.post_install.office365 || { enabled: false }),
                enabled: v,
              },
            })
          }
          actions={
            <Button
              size="sm"
              variant="outline"
              onClick={onDownloadOffice365}
              disabled={
                Boolean(snapshot.office365?.downloading) ||
                snapshot.office365?.can_auto_download === false
              }
              title={
                snapshot.office365?.can_auto_download === false
                  ? "Tự tải ODT chỉ hỗ trợ khi Server chạy trên Windows"
                  : undefined
              }
            >
              <Download className="mr-1.5 size-3.5" />
              {snapshot.office365?.downloading ? "Đang tải Office..." : "Tải bộ cài Office"}
            </Button>
          }
        />

        <Separator />

        <WingetAppPicker
          label="Ứng dụng cài tự động (Winget-Lite)"
          presets={catalog?.winget_presets ?? []}
          selected={draft.post_install.winget_packages ?? []}
          onToggle={(id) => onToggleItem("winget_packages", id)}
          customValue={wingetCustomText}
          onCustomChange={onWingetCustomChange}
        />

        <Separator />

        <BuiltinTaskPicker
          label={`${catalog?.builtin_tasks?.length ?? 0} Tiện ích tối ưu Windows`}
          tasks={catalog?.builtin_tasks ?? []}
          selected={draft.post_install.builtin_tasks ?? []}
          onToggle={(id) => onToggleItem("builtin_tasks", id)}
        />

        <Separator />

        <div className="flex justify-end">
          <Button onClick={onSave} disabled={saving}>
            <Save className="mr-1.5 size-4" />
            {saving ? "Đang lưu..." : "Lưu cấu hình Post-Install"}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

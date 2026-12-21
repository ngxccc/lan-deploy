import { Save } from "lucide-react";
import {
  Button,
  Card,
  CardContent,
  Input,
  Label,
  Separator,
  Switch,
} from "@/index";
import { BuiltinTaskPicker } from "@/components/builtin-task-picker";
import { SectionCardHeader } from "@/components/section-card-header";
import { SwitchField } from "@/components/switch-field";
import { WingetAppPicker } from "@/components/winget-app-picker";
import type { DeployConfig, ServerSnapshot } from "@/types/api";
import { Office365Section } from "./office365-section";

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
      <SectionCardHeader
        title="Tác vụ tự chạy sau khi bung Windows (Post-Install)"
        description="Các mục chọn ở đây sẽ tự động chạy trong lần khởi động đầu tiên sau khi bung ảnh PXE (và có thể nạp lại bên tab Phòng máy Windows)."
        actions={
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
        }
      />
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

        <div className="space-y-3">
          <SwitchField
            title="Bỏ qua màn hình thiết lập Windows (OOBE) & tắt thu thập dữ liệu"
            description="Chèn C:\Windows\Panther\unattend.xml để bỏ qua chọn vùng, EULA, tắt toàn bộ tùy chọn Privacy/Telemetry (ProtectYourPC=3), tạo tài khoản Administrator cục bộ và tự đăng nhập vào Desktop."
            checked={Boolean(draft.post_install.skip_oobe)}
            onCheckedChange={(v) => onPatchPostInstall({ skip_oobe: v })}
          />
          {draft.post_install.skip_oobe && (
            <div className="max-w-xs space-y-1.5">
              <Label htmlFor="pi-oobe-user">Tên tài khoản Administrator tự tạo</Label>
              <Input
                id="pi-oobe-user"
                placeholder="Admin"
                maxLength={20}
                value={draft.post_install.oobe_username ?? ""}
                onChange={(e) => onPatchPostInstall({ oobe_username: e.target.value })}
              />
            </div>
          )}
        </div>

        <Separator />

        <Office365Section
          status={snapshot.office365}
          config={draft.post_install.office365}
          onChange={(office365) => onPatchPostInstall({ office365 })}
          onDownload={onDownloadOffice365}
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

import { Download, Save } from "lucide-react";
import {
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Checkbox,
  Input,
  Label,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
  Separator,
  Switch,
} from "@/index";
import { BuiltinTaskPicker } from "@/components/builtin-task-picker";
import { SwitchField } from "@/components/switch-field";
import { WingetAppPicker } from "@/components/winget-app-picker";
import { formatBytes } from "@/lib/api";
import type { DeployConfig, Office365Config, ServerSnapshot } from "@/types/api";

const OFFICE_PRODUCTS = [
  { value: "O365ProPlusRetail", label: "Microsoft 365 Apps for Enterprise", defaultChannel: "Current" },
  { value: "O365BusinessRetail", label: "Microsoft 365 Apps for Business", defaultChannel: "Current" },
  { value: "ProPlus2024Volume", label: "Office LTSC ProPlus 2024 (VL)", defaultChannel: "PerpetualVL2024" },
  { value: "Standard2024Volume", label: "Office LTSC Standard 2024 (VL)", defaultChannel: "PerpetualVL2024" },
  { value: "ProPlus2021Volume", label: "Office LTSC ProPlus 2021 (VL)", defaultChannel: "PerpetualVL2021" },
  { value: "Standard2021Volume", label: "Office LTSC Standard 2021 (VL)", defaultChannel: "PerpetualVL2021" },
  { value: "ProPlus2019Volume", label: "Office ProPlus 2019 (VL)", defaultChannel: "PerpetualVL2019" },
] as const;

const OFFICE_CHANNELS = [
  "Current",
  "MonthlyEnterprise",
  "SemiAnnual",
  "PerpetualVL2024",
  "PerpetualVL2021",
  "PerpetualVL2019",
] as const;

const OFFICE_LANGUAGES = ["en-us", "vi-vn", "ja-jp", "zh-cn", "ko-kr", "fr-fr"] as const;

const OFFICE_APPS = [
  "Word",
  "Excel",
  "PowerPoint",
  "Outlook",
  "OneNote",
  "Access",
  "Publisher",
  "Teams",
  "OneDrive",
] as const;

const DEFAULT_OFFICE_CFG: Office365Config = {
  enabled: false,
  product_id: "O365ProPlusRetail",
  arch: "64",
  channel: "Current",
  languages: ["en-us"],
  apps: ["Word", "Excel", "PowerPoint"],
  remove_msi: true,
  update_enabled: true,
};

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

        <SwitchField
          title="Cài Microsoft Office 365 / Suite qua LAN (ODT)"
          description={
            snapshot.office365?.ready
              ? `Bộ cài sẵn sàng (${formatBytes(snapshot.office365.total_bytes)}, ${snapshot.office365.file_count} tệp)`
              : snapshot.office365?.downloading
                ? `Đang tải: ${snapshot.office365.download_stage || "..."} (${formatBytes(snapshot.office365.total_bytes || 0)} · ${snapshot.office365.file_count || 0} tệp)`
                : snapshot.office365?.download_error
                  ? `Lỗi tải Office: ${snapshot.office365.download_error}`
                  : "Chưa tải bộ cài Office về Server"
          }
          checked={Boolean(draft.post_install.office365?.enabled)}
          onCheckedChange={(v) =>
            onPatchPostInstall({
              office365: {
                ...DEFAULT_OFFICE_CFG,
                ...(draft.post_install.office365 || {}),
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
              {snapshot.office365?.downloading
                ? `Đang tải (${formatBytes(snapshot.office365.total_bytes || 0)})...`
                : "Tải bộ cài Office"}
            </Button>
          }
        />

        {draft.post_install.office365?.enabled && (() => {
          const officeCfg: Office365Config = {
            ...DEFAULT_OFFICE_CFG,
            ...draft.post_install.office365,
          };
          const patchOffice = (patch: Partial<Office365Config>) =>
            onPatchPostInstall({ office365: { ...officeCfg, ...patch } });
          const langs = officeCfg.languages?.length ? officeCfg.languages : ["en-us"];
          const apps = officeCfg.apps?.length ? officeCfg.apps : ["Word", "Excel", "PowerPoint"];
          const toggleOfficeList = (field: "languages" | "apps", item: string) => {
            const current = field === "languages" ? langs : apps;
            const next = current.includes(item)
              ? current.filter((x) => x !== item)
              : [...current, item];
            if (next.length === 0) return;
            patchOffice({ [field]: next });
          };
          return (
            <div className="space-y-3 rounded-lg border border-border bg-muted/20 p-4">
              <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
                <div className="space-y-1">
                  <Label>Phiên bản Office (Product ID)</Label>
                  <Select
                    value={officeCfg.product_id || "O365ProPlusRetail"}
                    onValueChange={(v) => {
                      if (!v) return;
                      const matched = OFFICE_PRODUCTS.find((p) => p.value === v);
                      patchOffice({
                        product_id: v,
                        ...(matched ? { channel: matched.defaultChannel } : {}),
                      });
                    }}
                  >
                    <SelectTrigger size="sm">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {OFFICE_PRODUCTS.map((p) => (
                        <SelectItem key={p.value} value={p.value}>
                          {p.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <div className="space-y-1">
                  <Label>Kênh cập nhật (Channel)</Label>
                  <Select
                    value={officeCfg.channel || "Current"}
                    onValueChange={(v) => v && patchOffice({ channel: v })}
                  >
                    <SelectTrigger size="sm">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {OFFICE_CHANNELS.map((ch) => (
                        <SelectItem key={ch} value={ch}>
                          {ch}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <div className="space-y-1">
                  <Label>Kiến trúc</Label>
                  <Select
                    value={officeCfg.arch || "64"}
                    onValueChange={(v) => v && patchOffice({ arch: v })}
                  >
                    <SelectTrigger size="sm">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="64">64-bit</SelectItem>
                      <SelectItem value="32">32-bit</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
              </div>

              <div className="space-y-1.5">
                <Label>Ngôn ngữ</Label>
                <div className="flex flex-wrap gap-3">
                  {OFFICE_LANGUAGES.map((lang) => (
                    <label key={lang} className="flex items-center gap-1.5 text-xs">
                      <Checkbox
                        checked={langs.includes(lang)}
                        onCheckedChange={() => toggleOfficeList("languages", lang)}
                      />
                      <span>{lang}</span>
                    </label>
                  ))}
                </div>
              </div>

              <div className="space-y-1.5">
                <Label>Ứng dụng cài đặt</Label>
                <div className="flex flex-wrap gap-3">
                  {OFFICE_APPS.map((app) => (
                    <label key={app} className="flex items-center gap-1.5 text-xs">
                      <Checkbox
                        checked={apps.includes(app)}
                        onCheckedChange={() => toggleOfficeList("apps", app)}
                      />
                      <span>{app}</span>
                    </label>
                  ))}
                </div>
              </div>

              <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
                <div className="flex flex-wrap items-center gap-4">
                  <label className="flex items-center gap-1.5 text-xs">
                    <Checkbox
                      checked={Boolean(officeCfg.remove_msi)}
                      onCheckedChange={(checked) => patchOffice({ remove_msi: Boolean(checked) })}
                    />
                    <span>Gỡ bản Office MSI cũ</span>
                  </label>
                  <label className="flex items-center gap-1.5 text-xs">
                    <Checkbox
                      checked={officeCfg.update_enabled !== false}
                      onCheckedChange={(checked) => patchOffice({ update_enabled: Boolean(checked) })}
                    />
                    <span>Bật tự động cập nhật</span>
                  </label>
                </div>
                <div className="space-y-1">
                  <Label htmlFor="office-pid-key">PID Key (tùy chọn, VL/LTSC)</Label>
                  <Input
                    id="office-pid-key"
                    placeholder="XXXXX-XXXXX-XXXXX-XXXXX-XXXXX"
                    value={officeCfg.pid_key || ""}
                    onChange={(e) => patchOffice({ pid_key: e.target.value })}
                  />
                </div>
              </div>
              <p className="text-[11px] text-muted-foreground">
                Lưu cấu hình Post-Install trước khi bấm <strong>Tải bộ cài Office</strong> để dùng đúng phiên bản/ngôn ngữ/ứng dụng đã chọn.
              </p>
            </div>
          );
        })()}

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

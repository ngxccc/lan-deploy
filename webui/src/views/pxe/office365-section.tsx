import { Download } from "lucide-react";
import { Button, buttonVariants, cn, Input, Label } from "@/index";
import { CheckboxField, CheckboxGroup } from "@/components/checkbox-field";
import { SelectField, type SelectOption } from "@/components/select-field";
import { SwitchField } from "@/components/switch-field";
import { formatBytes } from "@/lib/api";
import type { Office365Config, Office365Status } from "@/types/api";

const OFFICE_PRODUCTS = [
  { value: "O365ProPlusRetail", label: "Microsoft 365 Apps for Enterprise", defaultChannel: "Current" },
  { value: "O365BusinessRetail", label: "Microsoft 365 Apps for Business", defaultChannel: "Current" },
  { value: "ProPlus2024Volume", label: "Office LTSC ProPlus 2024 (VL)", defaultChannel: "PerpetualVL2024" },
  { value: "Standard2024Volume", label: "Office LTSC Standard 2024 (VL)", defaultChannel: "PerpetualVL2024" },
  { value: "ProPlus2021Volume", label: "Office LTSC ProPlus 2021 (VL)", defaultChannel: "PerpetualVL2021" },
  { value: "Standard2021Volume", label: "Office LTSC Standard 2021 (VL)", defaultChannel: "PerpetualVL2021" },
  { value: "ProPlus2019Volume", label: "Office ProPlus 2019 (VL)", defaultChannel: "PerpetualVL2019" },
] as const;

const OFFICE_PRODUCT_OPTIONS: SelectOption[] = OFFICE_PRODUCTS.map((p) => ({
  value: p.value,
  label: p.label,
}));

const OFFICE_CHANNEL_OPTIONS: SelectOption[] = [
  "Current",
  "MonthlyEnterprise",
  "SemiAnnual",
  "PerpetualVL2024",
  "PerpetualVL2021",
  "PerpetualVL2019",
].map((ch) => ({ value: ch, label: ch }));

const OFFICE_ARCH_OPTIONS: SelectOption[] = [
  { value: "64", label: "64-bit" },
  { value: "32", label: "32-bit" },
];

const OFFICE_LANGUAGE_OPTIONS = ["en-us", "vi-vn", "ja-jp", "zh-cn", "ko-kr", "fr-fr"].map(
  (lang) => ({ id: lang, label: lang })
);

const OFFICE_APP_OPTIONS = [
  "Word",
  "Excel",
  "PowerPoint",
  "Outlook",
  "OneNote",
  "Access",
  "Publisher",
  "Teams",
  "OneDrive",
].map((app) => ({ id: app, label: app }));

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

interface Office365SectionProps {
  status?: Office365Status;
  config?: Office365Config;
  onChange: (next: Office365Config) => void;
  onDownload: () => void;
}

export function Office365Section({
  status,
  config,
  onChange,
  onDownload,
}: Office365SectionProps) {
  const officeCfg: Office365Config = {
    ...DEFAULT_OFFICE_CFG,
    ...config,
  };
  const patchOffice = (patch: Partial<Office365Config>) =>
    onChange({ ...officeCfg, ...patch });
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

  const description = status?.ready
    ? `Bộ cài sẵn sàng (${formatBytes(status.total_bytes)}, ${status.file_count} tệp)`
    : status?.downloading
      ? `Đang tải: ${status.download_stage || "..."} (${formatBytes(status.total_bytes || 0)} · ${status.file_count || 0} tệp)`
      : status?.download_error
        ? `Lỗi tải Office: ${status.download_error}`
        : "Chưa tải bộ cài Office về Server";

  return (
    <div className="space-y-3">
      <SwitchField
        title="Cài Microsoft Office 365 / Suite qua LAN (ODT)"
        description={description}
        checked={Boolean(config?.enabled)}
        onCheckedChange={(v) => patchOffice({ enabled: v })}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            {status?.ready && (
              <a
                href="/office365/install.cmd"
                download
                className={cn(buttonVariants({ size: "sm", variant: "default" }), "gap-1.5")}
                title="Chạy trên máy Windows đã cài sẵn (không cần Agent): ưu tiên SMB share, tự fallback HTTP"
              >
                <Download className="size-3.5" />
                Tải script cài (.cmd)
              </a>
            )}
            <Button
              size="sm"
              variant="outline"
              onClick={onDownload}
              disabled={Boolean(status?.downloading) || status?.can_auto_download === false}
              title={
                status?.can_auto_download === false
                  ? "Tự tải ODT chỉ hỗ trợ khi Server chạy trên Windows"
                  : undefined
              }
            >
              <Download className="mr-1.5 size-3.5" />
              {status?.downloading
                ? `Đang tải (${formatBytes(status.total_bytes || 0)})...`
                : "Tải bộ cài Office"}
            </Button>
          </div>
        }
      />

      {config?.enabled && (
        <div className="space-y-3 rounded-lg border border-border bg-muted/20 p-4">
          <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
            <div className="space-y-1">
              <Label>Phiên bản Office (Product ID)</Label>
              <SelectField
                size="sm"
                value={officeCfg.product_id || "O365ProPlusRetail"}
                options={OFFICE_PRODUCT_OPTIONS}
                onValueChange={(v) => {
                  const matched = OFFICE_PRODUCTS.find((p) => p.value === v);
                  patchOffice({
                    product_id: v,
                    ...(matched ? { channel: matched.defaultChannel } : {}),
                  });
                }}
              />
            </div>
            <div className="space-y-1">
              <Label>Kênh cập nhật (Channel)</Label>
              <SelectField
                size="sm"
                value={officeCfg.channel || "Current"}
                options={OFFICE_CHANNEL_OPTIONS}
                onValueChange={(v) => patchOffice({ channel: v })}
              />
            </div>
            <div className="space-y-1">
              <Label>Kiến trúc</Label>
              <SelectField
                size="sm"
                value={officeCfg.arch || "64"}
                options={OFFICE_ARCH_OPTIONS}
                onValueChange={(v) => patchOffice({ arch: v })}
              />
            </div>
          </div>

          <div className="space-y-1.5">
            <Label>Ngôn ngữ</Label>
            <CheckboxGroup
              options={OFFICE_LANGUAGE_OPTIONS}
              selected={langs}
              onToggle={(id) => toggleOfficeList("languages", id)}
              className="gap-3"
              itemClassName="border-0 bg-transparent p-0 gap-1.5"
            />
          </div>

          <div className="space-y-1.5">
            <Label>Ứng dụng cài đặt</Label>
            <CheckboxGroup
              options={OFFICE_APP_OPTIONS}
              selected={apps}
              onToggle={(id) => toggleOfficeList("apps", id)}
              className="gap-3"
              itemClassName="border-0 bg-transparent p-0 gap-1.5"
            />
          </div>

          <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
            <div className="flex flex-wrap items-center gap-4">
              <CheckboxField
                label="Gỡ bản Office MSI cũ"
                checked={Boolean(officeCfg.remove_msi)}
                onCheckedChange={(checked) => patchOffice({ remove_msi: checked })}
                className="gap-1.5"
              />
              <CheckboxField
                label="Bật tự động cập nhật"
                checked={officeCfg.update_enabled !== false}
                onCheckedChange={(checked) => patchOffice({ update_enabled: checked })}
                className="gap-1.5"
              />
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
      )}
    </div>
  );
}

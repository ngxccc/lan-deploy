import { useState } from "react";
import { AlertTriangle, CheckCircle2, ChevronDown, ChevronRight, Save, Share2 } from "lucide-react";
import {
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Input,
  Label,
  Separator,
  Switch,
} from "@/index";
import { CheckboxField } from "@/components/checkbox-field";
import { SelectField, type SelectOption } from "@/components/select-field";
import { SwitchField } from "@/components/switch-field";
import { formatBytes } from "@/lib/api";
import { POST_ACTION_LABELS } from "@/lib/pxe-utils";
import type {
  DeployConfig,
  ImageFile,
  LayoutMode,
  PostAction,
  SMBDetectionInfo,
} from "@/types/api";
import { PartitionLayoutFields } from "./partition-layout-fields";

interface PXEConfigTabProps {
  draft: DeployConfig;
  images: ImageFile[];
  isProxy: boolean;
  serverIP?: string;
  smbDetection?: SMBDetectionInfo;
  saving: boolean;
  smbPasswordInput: string;
  clearSmbPassword: boolean;
  onSmbPasswordChange: (val: string) => void;
  onClearSmbPasswordChange: (val: boolean) => void;
  onPatchDraft: (patch: Partial<DeployConfig>) => void;
  onAutoShareSMB: () => void;
  onSave: () => void;
}

const POST_ACTION_OPTIONS: SelectOption[] = (
  ["reboot", "shutdown", "idle"] as const
).map((action) => ({
  value: action,
  label: POST_ACTION_LABELS[action],
}));

export function PXEConfigTab({
  draft,
  images,
  isProxy,
  serverIP,
  smbDetection,
  saving,
  smbPasswordInput,
  clearSmbPassword,
  onSmbPasswordChange,
  onClearSmbPasswordChange,
  onPatchDraft,
  onAutoShareSMB,
  onSave,
}: PXEConfigTabProps) {
  const [showAdvanced, setShowAdvanced] = useState(false);

  const imageOptions: SelectOption[] = [
    { value: "__none__", label: "-- Chọn file ảnh trong images/ --" },
    ...images.map((img) => ({
      value: img.name,
      label: `${img.name} (${formatBytes(img.size_bytes)} · ${img.engine})`,
    })),
  ];

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">Cấu hình bung ảnh, chia ổ đĩa</CardTitle>
        <CardDescription>
          Chọn ảnh hệ điều hành, kiểu phân vùng và hành động sau khi bung xong.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-5">
        <div className="space-y-1.5">
          <Label htmlFor="pxe-image">File ảnh hệ điều hành</Label>
          <SelectField
            id="pxe-image"
            value={draft.image_name || "__none__"}
            options={imageOptions}
            placeholder={draft.image_name || "-- Chọn file ảnh trong images/ --"}
            onValueChange={(v) => {
              const nextName = v === "__none__" ? "" : v;
              const img = images.find((i) => i.name === nextName);
              onPatchDraft({
                image_name: nextName,
                ...(img ? { engine: img.engine } : {}),
              });
            }}
          />
        </div>

        <PartitionLayoutFields
          mode={draft.layout_mode}
          cSizeGb={draft.c_size_gb}
          customPartitions={draft.custom_partitions ?? []}
          allowScaleDown={draft.allow_scale_down}
          selectId="pxe-layout"
          cSizeInputId="pxe-c-size"
          onModeChange={(mode) => {
            if (mode !== "default") onPatchDraft({ layout_mode: mode as LayoutMode });
          }}
          onCSizeChange={(gb) => onPatchDraft({ c_size_gb: gb })}
          onCustomPartitionsChange={(next) => onPatchDraft({ custom_partitions: next })}
          onAllowScaleDownChange={(checked) => onPatchDraft({ allow_scale_down: checked })}
        />

        <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
          <div className="space-y-1.5">
            <Label htmlFor="pxe-conc">Số máy bung đồng thời (1–20)</Label>
            <Input
              id="pxe-conc"
              type="number"
              min={1}
              max={20}
              value={draft.max_concurrency}
              onChange={(e) =>
                onPatchDraft({ max_concurrency: parseInt(e.target.value, 10) || 5 })
              }
            />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="pxe-post-act">Sau khi bung xong</Label>
            <SelectField
              id="pxe-post-act"
              value={draft.post_action}
              options={POST_ACTION_OPTIONS}
              onValueChange={(v) => onPatchDraft({ post_action: v as PostAction })}
            />
          </div>
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <Label htmlFor="pxe-prefix">Tiền tố đặt tên máy (VD: PC-)</Label>
              <div className="flex items-center gap-2">
                <span className="text-xs text-muted-foreground">Tự đổi tên</span>
                <Switch
                  checked={draft.assign_hostname}
                  onCheckedChange={(checked) => onPatchDraft({ assign_hostname: checked })}
                />
              </div>
            </div>
            <div className="flex gap-2">
              <Input
                id="pxe-prefix"
                disabled={!draft.assign_hostname}
                value={draft.hostname_prefix}
                onChange={(e) => onPatchDraft({ hostname_prefix: e.target.value })}
              />
              <Input
                type="number"
                min={1}
                max={999}
                className="w-20"
                disabled={!draft.assign_hostname}
                value={draft.hostname_start_num}
                onChange={(e) =>
                  onPatchDraft({ hostname_start_num: parseInt(e.target.value, 10) || 1 })
                }
              />
            </div>
          </div>
        </div>

        <Separator />

        <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
          <div className="space-y-3">
            <div className="flex items-center justify-between">
              <span className="text-sm font-semibold">Truyền ảnh nhanh qua SMB</span>
              {smbDetection?.detected_url ? (
                <span className="inline-flex items-center gap-1 text-xs font-medium text-[var(--status-positive)]">
                  <CheckCircle2 className="size-3.5" />
                  Đã share: {smbDetection.detected_url}
                </span>
              ) : (
                <Button size="sm" variant="outline" onClick={onAutoShareSMB}>
                  <Share2 className="mr-1.5 size-3.5" />
                  Tự chia sẻ SMB
                </Button>
              )}
            </div>
            {!smbDetection?.detected_url && !draft.smb_share_url?.trim() && (
              <div className="flex items-start gap-2 rounded-md border border-[var(--status-warning)]/40 bg-[var(--status-warning)]/10 px-3 py-2 text-xs text-[var(--status-warning)]">
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
                <span>
                  Chưa tạo SMB share cho <code>images/</code>. Nếu bỏ qua, máy trạm sẽ fallback về HTTP (chậm hơn đáng kể khi bung ảnh lớn).
                </span>
              </div>
            )}
            <Input
              placeholder={
                smbDetection?.suggested_url ||
                smbDetection?.detected_url ||
                (serverIP ? `//${serverIP}/images` : "//<server-ip>/images")
              }
              value={draft.smb_share_url || ""}
              onChange={(e) => onPatchDraft({ smb_share_url: e.target.value })}
            />
            <div className="grid grid-cols-2 gap-2">
              <Input
                placeholder="SMB Username (tùy chọn)"
                value={draft.smb_username || ""}
                onChange={(e) => onPatchDraft({ smb_username: e.target.value })}
              />
              <Input
                type="password"
                placeholder={
                  draft.has_smb_password
                    ? "Đã lưu mật khẩu (để trống giữ nguyên)"
                    : "SMB Password"
                }
                value={smbPasswordInput}
                onChange={(e) => onSmbPasswordChange(e.target.value)}
              />
            </div>
            {draft.has_smb_password && (
              <CheckboxField
                checked={clearSmbPassword}
                onCheckedChange={onClearSmbPasswordChange}
                className="text-muted-foreground"
                label="Xóa mật khẩu SMB đã lưu"
              />
            )}
          </div>

          <div className="divide-y divide-border">
            <SwitchField
              title="Phát sóng Multicast (1 luồng cho cả phòng)"
              description="Phù hợp khi bung đồng loạt 5–50 máy cùng lúc."
              checked={draft.multicast_enabled}
              onCheckedChange={(v) => onPatchDraft({ multicast_enabled: v })}
            />
            <SwitchField
              title="Auto-Approve (tự duyệt máy PXE)"
              description={
                isProxy
                  ? "Bị khóa ở chế độ ProxyDHCP để tránh bung nhầm máy ngoài."
                  : "Đang ở Standalone DHCP — có thể bật tự duyệt."
              }
              disabled={isProxy}
              checked={!isProxy && draft.auto_approve}
              onCheckedChange={(v) => onPatchDraft({ auto_approve: v })}
            />
          </div>
        </div>

        <div className="border-t border-border pt-2">
          <button
            type="button"
            onClick={() => setShowAdvanced(!showAdvanced)}
            className="flex w-full items-center justify-between py-2 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground"
          >
            <span>
              Tùy chọn kỹ thuật nâng cao (Multicast bitrate, UDP port, Auto-Tune)
            </span>
            {showAdvanced ? <ChevronDown className="size-4" /> : <ChevronRight className="size-4" />}
          </button>
          {showAdvanced && (
            <div className="grid grid-cols-1 gap-4 pt-3 sm:grid-cols-2 lg:grid-cols-4">
              <div className="space-y-1.5">
                <Label>Số máy tối thiểu Multicast</Label>
                <Input
                  type="number"
                  min={1}
                  max={100}
                  value={draft.multicast_min_clients}
                  onChange={(e) =>
                    onPatchDraft({
                      multicast_min_clients: parseInt(e.target.value, 10) || 2,
                    })
                  }
                />
              </div>
              <div className="space-y-1.5">
                <Label>Chờ đợt Multicast (giây)</Label>
                <Input
                  type="number"
                  min={5}
                  max={600}
                  value={draft.multicast_wait_sec}
                  onChange={(e) =>
                    onPatchDraft({
                      multicast_wait_sec: parseInt(e.target.value, 10) || 30,
                    })
                  }
                />
              </div>
              <div className="space-y-1.5">
                <Label>Cổng UDP cơ sở</Label>
                <Input
                  type="number"
                  step={2}
                  value={draft.multicast_port_base}
                  onChange={(e) =>
                    onPatchDraft({
                      multicast_port_base: parseInt(e.target.value, 10) || 9000,
                    })
                  }
                />
              </div>
              <div className="space-y-1.5">
                <Label>Giới hạn tốc độ (VD: 800m)</Label>
                <Input
                  value={draft.multicast_max_bitrate || ""}
                  onChange={(e) => onPatchDraft({ multicast_max_bitrate: e.target.value })}
                />
              </div>
              <CheckboxField
                checked={draft.network_auto_tune}
                onCheckedChange={(v) => onPatchDraft({ network_auto_tune: v })}
                className="sm:col-span-2"
                label="Bật Network Auto-Tune (tự điều tiết tốc độ Multicast/Unicast theo nghẽn mạng)"
              />
              <CheckboxField
                checked={draft.sync_rtc}
                onCheckedChange={(v) => onPatchDraft({ sync_rtc: v })}
                className="sm:col-span-2"
                label="Đồng bộ giờ phần cứng RTC từ máy chủ trước khi khởi động Windows"
              />
              {(draft.engine === "terabyte" ||
                draft.image_name.toLowerCase().endsWith(".tbi")) && (
                <div className="space-y-1.5 sm:col-span-2">
                  <Label>ID phân vùng .tbi mặc định (tùy chọn)</Label>
                  <Input
                    placeholder="Để trống để tự hỏi hoặc chọn tất cả (VD: 1, all)"
                    value={draft.tbi_image_part_id || ""}
                    onChange={(e) => onPatchDraft({ tbi_image_part_id: e.target.value })}
                  />
                </div>
              )}
            </div>
          )}
        </div>

        <div className="flex justify-end">
          <Button onClick={onSave} disabled={saving}>
            <Save className="mr-1.5 size-4" />
            {saving ? "Đang lưu..." : "Lưu cấu hình bung ảnh"}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

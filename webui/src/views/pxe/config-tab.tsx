import { useState } from "react";
import { AlertTriangle, CheckCircle2, ChevronDown, ChevronRight, Plus, Save, Share2, Trash2 } from "lucide-react";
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
import { formatBytes } from "@/lib/api";
import type {
  CustomPartitionSpec,
  DeployConfig,
  ImageFile,
  LayoutMode,
  PostAction,
  SMBDetectionInfo,
} from "@/types/api";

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
  onAddPartition: () => void;
  onUpdatePartition: (idx: number, patch: Partial<CustomPartitionSpec>) => void;
  onRemovePartition: (idx: number) => void;
  onAutoShareSMB: () => void;
  onSave: () => void;
}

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
  onAddPartition,
  onUpdatePartition,
  onRemovePartition,
  onAutoShareSMB,
  onSave,
}: PXEConfigTabProps) {
  const [showAdvanced, setShowAdvanced] = useState(false);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">Cấu hình bung ảnh, chia ổ đĩa</CardTitle>
        <CardDescription>
          Chọn ảnh hệ điều hành, kiểu phân vùng và hành động sau khi bung xong.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-5">
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
          <div className="space-y-1.5">
            <Label htmlFor="pxe-image">File ảnh hệ điều hành</Label>
            {(() => {
              const selectedImg = images.find((i) => i.name === draft.image_name);
              const imgLabel = selectedImg
                ? `${selectedImg.name} (${formatBytes(selectedImg.size_bytes)} · ${selectedImg.engine})`
                : draft.image_name || "-- Chọn file ảnh trong images/ --";
              return (
                <Select
                  value={draft.image_name || "__none__"}
                  onValueChange={(v) => {
                    const nextName = !v || v === "__none__" ? "" : v;
                    const img = images.find((i) => i.name === nextName);
                    onPatchDraft({
                      image_name: nextName,
                      ...(img ? { engine: img.engine } : {}),
                    });
                  }}
                >
                  <SelectTrigger id="pxe-image">
                    <SelectValue>{imgLabel}</SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__none__">-- Chọn file ảnh trong images/ --</SelectItem>
                    {images.map((img) => (
                      <SelectItem key={img.name} value={img.name}>
                        {img.name} ({formatBytes(img.size_bytes)} · {img.engine})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              );
            })()}
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="pxe-layout">Kiểu chia phân vùng</Label>
            <Select
              value={draft.layout_mode}
              onValueChange={(v) => {
                if (v) onPatchDraft({ layout_mode: v as LayoutMode });
              }}
            >
              <SelectTrigger id="pxe-layout">
                <SelectValue>
                  {draft.layout_mode === "split_cd"
                    ? "Chia 2 ổ C: (Windows) + D: (Data)"
                    : draft.layout_mode === "full_c"
                      ? "Gộp 1 ổ C: duy nhất (toàn bộ đĩa)"
                      : "Tùy chỉnh nhiều phân vùng (1–4 ổ)"}
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="split_cd">Chia 2 ổ C: (Windows) + D: (Data)</SelectItem>
                <SelectItem value="full_c">Gộp 1 ổ C: duy nhất (toàn bộ đĩa)</SelectItem>
                <SelectItem value="custom">Tùy chỉnh nhiều phân vùng (1–4 ổ)</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>

        {draft.layout_mode === "split_cd" && (
          <div className="space-y-2.5">
            <div className="max-w-xs space-y-1.5">
              <Label htmlFor="pxe-c-size">Dung lượng ổ C: (GB)</Label>
              <Input
                id="pxe-c-size"
                type="number"
                min={20}
                max={4000}
                value={draft.c_size_gb}
                onChange={(e) =>
                  onPatchDraft({ c_size_gb: parseInt(e.target.value, 10) || 100 })
                }
              />
            </div>
            <label className="flex items-center gap-2 text-xs text-muted-foreground">
              <Checkbox
                checked={draft.allow_scale_down}
                onCheckedChange={(v) => onPatchDraft({ allow_scale_down: Boolean(v) })}
              />
              <span>
                Cho phép tự co giãn dung lượng ổ C: (tự chuyển sang Full C: khi ổ đĩa máy trạm nhỏ hơn cấu hình)
              </span>
            </label>
          </div>
        )}

        {draft.layout_mode === "custom" && (
          <div className="space-y-2.5 border-t border-border pt-4">
            <div className="flex items-center justify-between">
              <span className="text-sm font-medium">Danh sách phân vùng tùy chỉnh (tối đa 4)</span>
              <Button
                size="sm"
                variant="outline"
                disabled={(draft.custom_partitions?.length || 0) >= 4}
                onClick={onAddPartition}
              >
                <Plus className="mr-1 size-3.5" />
                Thêm ổ
              </Button>
            </div>
            {(draft.custom_partitions ?? []).map((part, idx) => (
              <div key={idx} className="grid grid-cols-1 gap-2 sm:grid-cols-4">
                <Input
                  placeholder="Nhãn (VD: Windows)"
                  value={part.label}
                  onChange={(e) => onUpdatePartition(idx, { label: e.target.value })}
                />
                <Input
                  type="number"
                  min={1}
                  disabled={Boolean(part.fill_remaining)}
                  value={part.size_gb}
                  onChange={(e) =>
                    onUpdatePartition(idx, { size_gb: parseInt(e.target.value, 10) || 50 })
                  }
                />
                <label className="flex items-center gap-2 text-xs">
                  <Checkbox
                    checked={Boolean(part.fill_remaining)}
                    onCheckedChange={(v) =>
                      onUpdatePartition(idx, { fill_remaining: Boolean(v) })
                    }
                  />
                  Lấy hết dung lượng còn lại
                </label>
                <Button size="sm" variant="ghost" onClick={() => onRemovePartition(idx)}>
                  <Trash2 className="size-4" />
                </Button>
              </div>
            ))}
          </div>
        )}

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
            <Select
              value={draft.post_action}
              onValueChange={(v) => {
                if (v) onPatchDraft({ post_action: v as PostAction });
              }}
            >
              <SelectTrigger id="pxe-post-act">
                <SelectValue>
                  {draft.post_action === "reboot"
                    ? "Khởi động lại vào Windows"
                    : draft.post_action === "shutdown"
                      ? "Tắt máy"
                      : "Giữ nguyên màn hình chờ"}
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="reboot">Khởi động lại vào Windows</SelectItem>
                <SelectItem value="shutdown">Tắt máy</SelectItem>
                <SelectItem value="idle">Giữ nguyên màn hình chờ</SelectItem>
              </SelectContent>
            </Select>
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
                <span className="inline-flex items-center gap-1 text-xs font-medium text-emerald-600 dark:text-emerald-400">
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
              <div className="flex items-start gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
                <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
                <span>
                  Chưa tạo SMB share cho <code>images/</code>. Nếu bỏ qua, máy trạm sẽ fallback về HTTP (chậm hơn đáng kể khi bung ảnh lớn).
                </span>
              </div>
            )}
            <Input
              placeholder={smbDetection?.suggested_url || smbDetection?.detected_url || (serverIP ? `//${serverIP}/images` : "//<server-ip>/images")}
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
              <label className="flex items-center gap-2 text-xs text-muted-foreground">
                <Checkbox
                  checked={clearSmbPassword}
                  onCheckedChange={(v) => onClearSmbPasswordChange(Boolean(v))}
                />
                Xóa mật khẩu SMB đã lưu
              </label>
            )}
          </div>

          <div className="space-y-3">
            <div className="flex items-center justify-between">
              <div>
                <div className="text-sm font-semibold">Phát sóng Multicast (1 luồng cho cả phòng)</div>
                <div className="text-xs text-muted-foreground">
                  Phù hợp khi bung đồng loạt 5–50 máy cùng lúc.
                </div>
              </div>
              <Switch
                checked={draft.multicast_enabled}
                onCheckedChange={(v) => onPatchDraft({ multicast_enabled: Boolean(v) })}
              />
            </div>
            <div className="flex items-center justify-between border-t border-border pt-3">
              <div>
                <div className="text-sm font-medium">Auto-Approve (tự duyệt máy PXE)</div>
                <div className="text-xs text-muted-foreground">
                  {isProxy
                    ? "Bị khóa ở chế độ ProxyDHCP để tránh bung nhầm máy ngoài."
                    : "Đang ở Standalone DHCP — có thể bật tự duyệt."}
                </div>
              </div>
              <Switch
                disabled={isProxy}
                checked={!isProxy && draft.auto_approve}
                onCheckedChange={(v) => onPatchDraft({ auto_approve: Boolean(v) })}
              />
            </div>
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
              <label className="flex items-center gap-2 text-xs sm:col-span-2">
                <Checkbox
                  checked={draft.network_auto_tune}
                  onCheckedChange={(v) => onPatchDraft({ network_auto_tune: Boolean(v) })}
                />
                Bật Network Auto-Tune (tự điều tiết tốc độ Multicast/Unicast theo nghẽn mạng)
              </label>
              <label className="flex items-center gap-2 text-xs sm:col-span-2">
                <Checkbox
                  checked={draft.sync_rtc}
                  onCheckedChange={(v) => onPatchDraft({ sync_rtc: Boolean(v) })}
                />
                Đồng bộ giờ phần cứng RTC từ máy chủ trước khi khởi động Windows
              </label>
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

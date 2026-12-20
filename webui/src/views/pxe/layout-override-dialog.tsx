import { useEffect, useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import {
  Button,
  Checkbox,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/index";
import { apiRequest, formatBytes } from "@/lib/api";
import type {
  ClientLayoutOverride,
  ClientStatus,
  CustomPartitionSpec,
  LayoutMode,
  ServerSnapshot,
} from "@/types/api";

interface LayoutOverrideDialogProps {
  client: ClientStatus | null;
  snapshot: ServerSnapshot;
  selectedDisks: Record<string, string>;
  onClose: () => void;
  onSetClientLayout?: (client: ClientStatus, override: ClientLayoutOverride | null) => Promise<void> | void;
}

export function LayoutOverrideDialog({
  client: layoutClient,
  snapshot,
  selectedDisks,
  onClose,
  onSetClientLayout,
}: LayoutOverrideDialogProps) {
  const [layoutMode, setLayoutMode] = useState<"default" | LayoutMode>("default");
  const [layoutCSizeGB, setLayoutCSizeGB] = useState<number>(60);
  const [layoutCustomParts, setLayoutCustomParts] = useState<CustomPartitionSpec[]>([
    { label: "Windows", size_gb: 60, fill_remaining: false },
    { label: "Data", size_gb: 0, fill_remaining: true },
  ]);
  const [layoutSaving, setLayoutSaving] = useState(false);

  useEffect(() => {
    if (!layoutClient) return;
    if (layoutClient.layout_override) {
      setLayoutMode(layoutClient.layout_override.layout_mode ?? "split_cd");
      setLayoutCSizeGB(layoutClient.layout_override.c_size_gb || 60);
      setLayoutCustomParts(
        layoutClient.layout_override.custom_partitions && layoutClient.layout_override.custom_partitions.length > 0
          ? layoutClient.layout_override.custom_partitions.map((p) => ({ ...p }))
          : [
              { label: "Windows", size_gb: 60, fill_remaining: false },
              { label: "Data", size_gb: 0, fill_remaining: true },
            ]
      );
    } else {
      const disks = layoutClient.registration.disks ?? [];
      const curPath = selectedDisks[layoutClient.id] || layoutClient.target_disk || disks[0]?.path || "";
      const diskInfo = disks.find((d) => d.path === curPath);
      const diskGiB = diskInfo ? Math.floor(diskInfo.size_bytes / (1024 * 1024 * 1024)) : 0;
      const suggestedC =
        diskGiB > 0 && diskGiB <= 140
          ? Math.max(40, Math.floor(diskGiB * 0.6))
          : Math.min(snapshot.config.c_size_gb || 100, 100);
      setLayoutMode(diskGiB > 0 && diskGiB < (snapshot.config.c_size_gb || 100) ? "full_c" : "split_cd");
      setLayoutCSizeGB(suggestedC);
      setLayoutCustomParts([
        { label: "Windows", size_gb: suggestedC, fill_remaining: false },
        { label: "Data", size_gb: 0, fill_remaining: true },
      ]);
    }
  }, [layoutClient, selectedDisks, snapshot.config.c_size_gb]);

  const setLayoutClient = (next: ClientStatus | null) => {
    if (!next) onClose();
  };

  return (
      <Dialog open={Boolean(layoutClient)} onOpenChange={(open) => !open && setLayoutClient(null)}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>
              Chia ổ riêng — {layoutClient?.display_name || layoutClient?.assigned_hostname || layoutClient?.id}
            </DialogTitle>
            <DialogDescription>
              Ghi đè cấu hình phân vùng riêng cho máy này (không ảnh hưởng cấu hình chung{" "}
              <code>{snapshot.config.layout_mode}</code>
              {snapshot.config.layout_mode === "split_cd" ? ` · C: ${snapshot.config.c_size_gb} GB` : ""}).
              {(() => {
                if (!layoutClient) return null;
                const ds = layoutClient.registration.disks ?? [];
                const p = selectedDisks[layoutClient.id] || layoutClient.target_disk || ds[0]?.path || "";
                const info = ds.find((d) => d.path === p);
                return info ? ` Ổ đang chọn: ${info.path} (${formatBytes(info.size_bytes)}).` : null;
              })()}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-4">
            <div className="space-y-1.5">
              <Label>Kiểu chia ổ cho máy này</Label>
              <Select
                value={layoutMode}
                onValueChange={(v) => {
                  if (v) setLayoutMode(v as "default" | LayoutMode);
                }}
              >
                <SelectTrigger>
                  <SelectValue>
                    {layoutMode === "default"
                      ? "Dùng theo cấu hình chung"
                      : layoutMode === "full_c"
                        ? "Gộp 1 ổ C: duy nhất (Full C:)"
                        : layoutMode === "split_cd"
                          ? "Chia 2 ổ C: + D: (tùy chỉnh dung lượng C:)"
                          : "Tùy chỉnh nhiều phân vùng (1–4 ổ)"}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="default">Dùng theo cấu hình chung</SelectItem>
                  <SelectItem value="full_c">Gộp 1 ổ C: duy nhất (Full C:)</SelectItem>
                  <SelectItem value="split_cd">Chia 2 ổ C: + D: (tùy chỉnh dung lượng C:)</SelectItem>
                  <SelectItem value="custom">Tùy chỉnh nhiều phân vùng (1–4 ổ)</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {layoutMode === "split_cd" && (
              <div className="space-y-1.5">
                <Label htmlFor="client-override-c-size">Dung lượng ổ C: riêng (GB)</Label>
                <Input
                  id="client-override-c-size"
                  type="number"
                  min={20}
                  max={4000}
                  value={layoutCSizeGB}
                  onChange={(e) => setLayoutCSizeGB(parseInt(e.target.value, 10) || 60)}
                />
              </div>
            )}

            {layoutMode === "custom" && (
              <div className="space-y-2.5 border-t border-border pt-3">
                <div className="flex items-center justify-between">
                  <span className="text-xs font-medium text-muted-foreground">
                    Phân vùng tùy chỉnh (tối đa 4 ổ: C:, D:, E:, F:)
                  </span>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={layoutCustomParts.length >= 4}
                    onClick={() =>
                      setLayoutCustomParts((prev) => [
                        ...prev,
                        { label: `Data${prev.length}`, size_gb: 30, fill_remaining: false },
                      ])
                    }
                  >
                    <Plus className="mr-1 size-3.5" />
                    Thêm ổ
                  </Button>
                </div>
                {layoutCustomParts.map((part, idx) => {
                  const letter = ["C", "D", "E", "F"][idx] || "?";
                  return (
                    <div key={idx} className="grid grid-cols-12 items-center gap-2">
                      <span className="col-span-1 font-mono text-xs font-semibold">{letter}:</span>
                      <Input
                        className="col-span-4 h-8 text-xs"
                        value={part.label}
                        placeholder="Nhãn ổ"
                        onChange={(e) =>
                          setLayoutCustomParts((prev) =>
                            prev.map((item, i) => (i === idx ? { ...item, label: e.target.value } : item))
                          )
                        }
                      />
                      <Input
                        className="col-span-3 h-8 text-xs"
                        type="number"
                        min={1}
                        disabled={part.fill_remaining}
                        value={part.fill_remaining ? "" : part.size_gb}
                        placeholder={part.fill_remaining ? "Phần còn lại" : "GB"}
                        onChange={(e) =>
                          setLayoutCustomParts((prev) =>
                            prev.map((item, i) =>
                              i === idx ? { ...item, size_gb: parseInt(e.target.value, 10) || 0 } : item
                            )
                          )
                        }
                      />
                      <label className="col-span-3 flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <Checkbox
                          checked={part.fill_remaining}
                          onCheckedChange={(v) =>
                            setLayoutCustomParts((prev) =>
                              prev.map((item, i) =>
                                i === idx
                                  ? { ...item, fill_remaining: Boolean(v), size_gb: Boolean(v) ? 0 : item.size_gb || 30 }
                                  : Boolean(v)
                                    ? { ...item, fill_remaining: false }
                                    : item
                              )
                            )
                          }
                        />
                        Còn lại
                      </label>
                      <div className="col-span-1 flex justify-end">
                        {idx > 0 && (
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            onClick={() =>
                              setLayoutCustomParts((prev) => prev.filter((_, i) => i !== idx))
                            }
                          >
                            <Trash2 className="size-3.5 text-destructive" />
                          </Button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" disabled={layoutSaving} onClick={() => setLayoutClient(null)}>
              Hủy
            </Button>
            <Button
              disabled={layoutSaving || !layoutClient}
              onClick={async () => {
                if (!layoutClient) return;
                setLayoutSaving(true);
                try {
                  const payload: ClientLayoutOverride | null =
                    layoutMode === "default"
                      ? null
                      : layoutMode === "full_c"
                        ? { layout_mode: "full_c" }
                        : layoutMode === "split_cd"
                          ? { layout_mode: "split_cd", c_size_gb: layoutCSizeGB }
                          : { layout_mode: "custom", custom_partitions: layoutCustomParts };
                  if (onSetClientLayout) {
                    await onSetClientLayout(layoutClient, payload);
                  } else {
                    await apiRequest(`/api/clients/${encodeURIComponent(layoutClient.id)}/layout`, {
                      method: "POST",
                      body: JSON.stringify({ layout_override: payload }),
                    });
                  }
                  setLayoutClient(null);
                } finally {
                  setLayoutSaving(false);
                }
              }}
            >
              {layoutSaving ? "Đang lưu..." : "Lưu chia ổ riêng"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
  );
}

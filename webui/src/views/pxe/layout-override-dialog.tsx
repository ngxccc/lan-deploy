import { useEffect, useState } from "react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  toast,
} from "@/index";
import { formatBytes } from "@/lib/api";
import { clientLabel, resolveClientDisk } from "@/lib/pxe-utils";
import { serverClient } from "@/lib/server-client";
import type {
  ClientLayoutOverride,
  ClientStatus,
  CustomPartitionSpec,
  ServerSnapshot,
} from "@/types/api";
import { PartitionLayoutFields, type LayoutModeValue } from "./partition-layout-fields";

interface LayoutOverrideDialogProps {
  client: ClientStatus | null;
  snapshot: ServerSnapshot;
  selectedDisks: Record<string, string>;
  onClose: () => void;
  onSetClientLayout?: (
    client: ClientStatus,
    override: ClientLayoutOverride | null
  ) => Promise<void> | void;
}

export function LayoutOverrideDialog({
  client: layoutClient,
  snapshot,
  selectedDisks,
  onClose,
  onSetClientLayout,
}: LayoutOverrideDialogProps) {
  const [layoutMode, setLayoutMode] = useState<LayoutModeValue>("default");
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
        layoutClient.layout_override.custom_partitions &&
          layoutClient.layout_override.custom_partitions.length > 0
          ? layoutClient.layout_override.custom_partitions.map((p) => ({ ...p }))
          : [
              { label: "Windows", size_gb: 60, fill_remaining: false },
              { label: "Data", size_gb: 0, fill_remaining: true },
            ]
      );
    } else {
      const disks = layoutClient.registration.disks ?? [];
      const curPath = resolveClientDisk(layoutClient, selectedDisks);
      const diskInfo = disks.find((d) => d.path === curPath);
      const diskGiB = diskInfo ? Math.floor(diskInfo.size_bytes / (1024 * 1024 * 1024)) : 0;
      const suggestedC =
        diskGiB > 0 && diskGiB <= 140
          ? Math.max(40, Math.floor(diskGiB * 0.6))
          : Math.min(snapshot.config.c_size_gb || 100, 100);
      setLayoutMode(
        diskGiB > 0 && diskGiB < (snapshot.config.c_size_gb || 100) ? "full_c" : "split_cd"
      );
      setLayoutCSizeGB(suggestedC);
      setLayoutCustomParts([
        { label: "Windows", size_gb: suggestedC, fill_remaining: false },
        { label: "Data", size_gb: 0, fill_remaining: true },
      ]);
    }
  }, [layoutClient, selectedDisks, snapshot.config.c_size_gb]);

  const selectedDiskInfo = (() => {
    if (!layoutClient) return null;
    const ds = layoutClient.registration.disks ?? [];
    const curPath = resolveClientDisk(layoutClient, selectedDisks);
    return ds.find((d) => d.path === curPath) ?? null;
  })();

  return (
    <Dialog open={Boolean(layoutClient)} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>
            Chia ổ riêng — {layoutClient ? clientLabel(layoutClient, true) : ""}
          </DialogTitle>
          <DialogDescription>
            Ghi đè cấu hình phân vùng riêng cho máy này (không ảnh hưởng cấu hình chung{" "}
            <code>{snapshot.config.layout_mode}</code>
            {snapshot.config.layout_mode === "split_cd"
              ? ` · C: ${snapshot.config.c_size_gb} GB`
              : ""}
            ).
            {selectedDiskInfo
              ? ` Ổ đang chọn: ${selectedDiskInfo.path} (${formatBytes(selectedDiskInfo.size_bytes)}).`
              : null}
          </DialogDescription>
        </DialogHeader>
        <PartitionLayoutFields
          mode={layoutMode}
          cSizeGb={layoutCSizeGB}
          customPartitions={layoutCustomParts}
          includeDefaultOption
          cSizeInputId="client-override-c-size"
          selectLabel="Kiểu chia ổ cho máy này"
          cSizeLabel="Dung lượng ổ C: riêng (GB)"
          cSizeDefaultFallback={60}
          onModeChange={setLayoutMode}
          onCSizeChange={setLayoutCSizeGB}
          onCustomPartitionsChange={setLayoutCustomParts}
        />
        <DialogFooter>
          <Button variant="outline" disabled={layoutSaving} onClick={onClose}>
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
                  await serverClient.setClientLayout(layoutClient.id, payload);
                }
                onClose();
              } catch (err) {
                if (!onSetClientLayout) {
                  toast.error(err instanceof Error ? err.message : "Lưu chia ổ riêng thất bại");
                }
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

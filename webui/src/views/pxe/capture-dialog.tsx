import { useEffect, useState } from "react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
} from "@/index";
import { SelectField, type SelectOption } from "@/components/select-field";
import { formatBytes } from "@/lib/api";
import { clientLabel } from "@/lib/pxe-utils";
import type { ClientStatus, ServerSnapshot, StartCaptureRequest } from "@/types/api";

interface CaptureDialogProps {
  client: ClientStatus | null;
  snapshot: ServerSnapshot;
  terabyteAvailable: boolean;
  onClose: () => void;
  onStartCapture?: (client: ClientStatus, req: StartCaptureRequest) => void;
  onAutoShareCapturesSMB?: () => void;
}

const CAPTURE_POST_ACTION_OPTIONS: SelectOption[] = [
  { value: "shutdown", label: "Tắt máy" },
  { value: "reboot", label: "Khởi động lại" },
  { value: "idle", label: "Giữ nguyên" },
];

export function CaptureDialog({
  client: captureClient,
  snapshot,
  terabyteAvailable,
  onClose,
  onStartCapture,
  onAutoShareCapturesSMB,
}: CaptureDialogProps) {
  const [captureEngine, setCaptureEngine] = useState<"wimlib" | "terabyte" | "partclone">("wimlib");
  const [captureOutput, setCaptureOutput] = useState("windows-golden.wim");
  const [captureCompression, setCaptureCompression] = useState<"lzx" | "xpress" | "lzms">("xpress");
  const [captureSourcePart, setCaptureSourcePart] = useState("");
  const [captureManualPart, setCaptureManualPart] = useState(false);
  const [capturePostAction, setCapturePostAction] = useState<"shutdown" | "reboot" | "idle">("shutdown");

  useEffect(() => {
    if (!captureClient) return;
    const scanned = captureClient.registration.capture_partitions ?? [];
    const preferred = scanned.find((p) => p.has_kernel && !p.hibernated && !p.bitlocker);
    const fallback = scanned.find((p) => p.has_kernel) ?? scanned[0];
    setCaptureEngine("wimlib");
    setCaptureOutput(captureClient.capture_output_name || "windows-golden.wim");
    setCaptureSourcePart(preferred?.path ?? fallback?.path ?? "");
    setCaptureManualPart(scanned.length === 0);
  }, [captureClient]);

  const engineOptions: SelectOption[] = [
    { value: "wimlib", label: "wimlib-imagex (.wim / .esd)" },
    { value: "partclone", label: "Partclone (.img.zst · Stream nhanh)" },
    ...(terabyteAvailable ? [{ value: "terabyte", label: "TeraByte imagel (.tbi)" }] : []),
  ];

  const compressionOptions: SelectOption[] =
    captureEngine === "partclone"
      ? [
          { value: "xpress", label: "Zstd -1 (Nhanh · Khuyên dùng)" },
          { value: "lzx", label: "Zstd -3 (Cân bằng)" },
          { value: "lzms", label: "Zstd -9 (Nhỏ nhất · Chậm)" },
        ]
      : [
          { value: "xpress", label: "XPRESS (Nhanh · Khuyên dùng)" },
          { value: "lzx", label: "LZX (Cân bằng)" },
          { value: "lzms", label: "LZMS (Nhỏ nhất · Chậm)" },
        ];

  const scanned = captureClient?.registration.capture_partitions ?? [];
  const disks = captureEngine === "terabyte" ? (captureClient?.registration.disks ?? []) : [];
  const formatPart = (p: (typeof scanned)[number]) => {
    const status = p.bitlocker
      ? "BitLocker"
      : p.hibernated
        ? "Hibernated"
        : p.has_kernel
          ? "Windows"
          : (p.fs_type || "NTFS").toUpperCase();
    return [p.path, p.label, p.size, `[${status}]`].filter(Boolean).join(" · ");
  };

  const sourceOptions: SelectOption[] = [
    ...disks.map((d) => ({
      value: d.path,
      label: `Toàn bộ ổ đĩa ${d.path} (${formatBytes(d.size_bytes)} · tất cả phân vùng)`,
      selectedLabel: `Toàn bộ ổ đĩa ${d.path} (tất cả phân vùng)`,
    })),
    ...scanned.map((p) => ({
      value: p.path,
      label: formatPart(p),
    })),
    { value: "__manual__", label: "Nhập tay đường dẫn phân vùng..." },
  ];

  return (
    <Dialog open={captureClient !== null} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Capture Windows thành file ảnh</DialogTitle>
          <DialogDescription>
            Máy trạm {captureClient ? clientLabel(captureClient) : ""} đang ở chế độ bảo vệ Capture (lan_mode=capture). File ảnh sẽ được ghi vào share captures/ rồi tự động chuyển sang images/.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 py-2">
          <div className="space-y-1">
            <Label>Engine capture</Label>
            <SelectField
              size="sm"
              value={captureEngine}
              options={engineOptions}
              onValueChange={(v) => {
                if (v !== "wimlib" && v !== "terabyte" && v !== "partclone") return;
                setCaptureEngine(v);
                setCaptureOutput((prev) => {
                  const base =
                    prev.trim().replace(/\.(img\.zst|partclone|wim|esd|tbi)$/i, "") ||
                    "windows-golden";
                  const ext = v === "terabyte" ? "tbi" : v === "partclone" ? "img.zst" : "wim";
                  return `${base}.${ext}`;
                });
              }}
            />
          </div>
          <div className="space-y-1">
            <Label htmlFor="capture-output">
              {captureEngine === "terabyte"
                ? "Tên file đầu ra (.tbi)"
                : captureEngine === "partclone"
                  ? "Tên file đầu ra (.img.zst / .partclone)"
                  : "Tên file đầu ra (.wim / .esd)"}
            </Label>
            <Input
              id="capture-output"
              value={captureOutput}
              onChange={(e) => setCaptureOutput(e.target.value)}
              placeholder={
                captureEngine === "terabyte"
                  ? "win11-golden.tbi"
                  : captureEngine === "partclone"
                    ? "win11-golden.img.zst"
                    : "win11-golden.wim"
              }
            />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1">
              <Label>Mức nén</Label>
              {captureEngine === "terabyte" ? (
                <div className="flex h-8 items-center rounded-md border border-border bg-muted/40 px-2.5 text-xs text-muted-foreground">
                  TeraByte chuẩn (--comp:1)
                </div>
              ) : (
                <SelectField
                  size="sm"
                  value={captureCompression}
                  options={compressionOptions}
                  onValueChange={(v) => {
                    if (v === "lzx" || v === "xpress" || v === "lzms") setCaptureCompression(v);
                  }}
                />
              )}
            </div>
            <div className="space-y-1">
              <Label>Sau khi capture</Label>
              <SelectField
                size="sm"
                value={capturePostAction}
                options={CAPTURE_POST_ACTION_OPTIONS}
                onValueChange={(v) => {
                  if (v === "shutdown" || v === "reboot" || v === "idle") {
                    setCapturePostAction(v);
                  }
                }}
              />
            </div>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="capture-part">Phân vùng Windows nguồn</Label>
            {scanned.length === 0 && disks.length === 0 ? (
              <>
                <Input
                  id="capture-part"
                  value={captureSourcePart}
                  onChange={(e) => setCaptureSourcePart(e.target.value)}
                  placeholder="Để trống để tự tìm phân vùng Windows (vd: /dev/sda3)"
                />
                <p className="text-[11px] text-muted-foreground">
                  Chưa tự phát hiện được phân vùng Windows khi đăng ký. Có thể để trống để quét lại hoặc nhập tay.
                </p>
              </>
            ) : (
              <div className="space-y-2">
                <SelectField
                  id="capture-part"
                  size="sm"
                  value={captureManualPart ? "__manual__" : captureSourcePart}
                  options={sourceOptions}
                  placeholder="Chọn phân vùng nguồn"
                  onValueChange={(v) => {
                    if (v === "__manual__") {
                      setCaptureManualPart(true);
                      setCaptureSourcePart("");
                    } else {
                      setCaptureManualPart(false);
                      setCaptureSourcePart(v);
                    }
                  }}
                />
                {captureManualPart && (
                  <Input
                    value={captureSourcePart}
                    onChange={(e) => setCaptureSourcePart(e.target.value)}
                    placeholder="vd: /dev/sda3 hoặc /dev/nvme0n1p3"
                  />
                )}
              </div>
            )}
          </div>
          {onAutoShareCapturesSMB && !snapshot.smb_detection?.captures_detected_url && (
            <div className="flex items-center justify-between rounded-md border border-border bg-muted/40 px-3 py-2 text-xs">
              <span className="text-muted-foreground">
                Cần SMB share ghi <code>captures/</code> trên server
              </span>
              <Button size="sm" variant="outline" onClick={onAutoShareCapturesSMB}>
                Tạo share captures/
              </Button>
            </div>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Hủy
          </Button>
          <Button
            disabled={!captureOutput.trim() || !captureClient || !onStartCapture}
            onClick={() => {
              if (!captureClient || !onStartCapture) return;
              onStartCapture(captureClient, {
                output_name: captureOutput.trim(),
                engine: captureEngine,
                compression: captureEngine === "terabyte" ? undefined : captureCompression,
                source_partition: captureSourcePart.trim() || undefined,
                post_action: capturePostAction,
              });
              onClose();
            }}
          >
            Bắt đầu Capture
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

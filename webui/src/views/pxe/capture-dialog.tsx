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
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/index";
import { formatBytes } from "@/lib/api";
import type { ClientStatus, ServerSnapshot, StartCaptureRequest } from "@/types/api";

interface CaptureDialogProps {
  client: ClientStatus | null;
  snapshot: ServerSnapshot;
  terabyteAvailable: boolean;
  onClose: () => void;
  onStartCapture?: (client: ClientStatus, req: StartCaptureRequest) => void;
  onAutoShareCapturesSMB?: () => void;
}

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
  const [captureCompression, setCaptureCompression] = useState<"lzx" | "xpress" | "lzms">("lzx");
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

  const setCaptureClient = (next: ClientStatus | null) => {
    if (!next) onClose();
  };

  return (
      <Dialog open={captureClient !== null} onOpenChange={(open) => { if (!open) setCaptureClient(null); }}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Capture Windows thành file ảnh</DialogTitle>
            <DialogDescription>
              Máy trạm {captureClient?.display_name || captureClient?.id} đang ở chế độ bảo vệ Capture (lan_mode=capture). File ảnh sẽ được ghi vào share captures/ rồi tự động chuyển sang images/.
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3 py-2">
            <div className="space-y-1">
              <Label>Engine capture</Label>
              <Select
                value={captureEngine}
                onValueChange={(v) => {
                  if (v !== "wimlib" && v !== "terabyte" && v !== "partclone") return;
                  setCaptureEngine(v);
                  setCaptureOutput((prev) => {
                    const base = prev.trim().replace(/\.(img\.zst|partclone|wim|esd|tbi)$/i, "") || "windows-golden";
                    const ext = v === "terabyte" ? "tbi" : v === "partclone" ? "img.zst" : "wim";
                    return `${base}.${ext}`;
                  });
                }}
              >
                <SelectTrigger size="sm">
                  <SelectValue>
                    {captureEngine === "terabyte"
                      ? "TeraByte imagel (.tbi)"
                      : captureEngine === "partclone"
                        ? "Partclone (.img.zst · Stream nhanh)"
                        : "wimlib-imagex (.wim / .esd)"}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="wimlib">wimlib-imagex (.wim / .esd)</SelectItem>
                  <SelectItem value="partclone">Partclone (.img.zst · Stream nhanh)</SelectItem>
                  {terabyteAvailable && (
                    <SelectItem value="terabyte">TeraByte imagel (.tbi)</SelectItem>
                  )}
                </SelectContent>
              </Select>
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
                  <Select value={captureCompression} onValueChange={(v) => { if (v === "lzx" || v === "xpress" || v === "lzms") setCaptureCompression(v); }}>
                    <SelectTrigger size="sm">
                      <SelectValue>
                        {captureEngine === "partclone"
                          ? (captureCompression === "lzx" ? "Zstd -3 (Chuẩn · Khuyên dùng)" : captureCompression === "xpress" ? "Zstd -1 (Nhanh)" : "Zstd -9 (Nhỏ nhất · Chậm)")
                          : (captureCompression === "lzx" ? "LZX (Chuẩn · Khuyên dùng)" : captureCompression === "xpress" ? "XPRESS (Nhanh)" : "LZMS (Nhỏ nhất · Chậm)")}
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="lzx">
                        {captureEngine === "partclone" ? "Zstd -3 (Chuẩn · Khuyên dùng)" : "LZX (Chuẩn · Khuyên dùng)"}
                      </SelectItem>
                      <SelectItem value="xpress">
                        {captureEngine === "partclone" ? "Zstd -1 (Nhanh)" : "XPRESS (Nhanh)"}
                      </SelectItem>
                      <SelectItem value="lzms">
                        {captureEngine === "partclone" ? "Zstd -9 (Nhỏ nhất · Chậm)" : "LZMS (Nhỏ nhất · Chậm)"}
                      </SelectItem>
                    </SelectContent>
                  </Select>
                )}
              </div>
              <div className="space-y-1">
                <Label>Sau khi capture</Label>
                <Select value={capturePostAction} onValueChange={(v) => { if (v === "shutdown" || v === "reboot" || v === "idle") setCapturePostAction(v); }}>
                  <SelectTrigger size="sm">
                    <SelectValue>
                      {capturePostAction === "shutdown" ? "Tắt máy" : capturePostAction === "reboot" ? "Khởi động lại" : "Giữ nguyên"}
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="shutdown">Tắt máy</SelectItem>
                    <SelectItem value="reboot">Khởi động lại</SelectItem>
                    <SelectItem value="idle">Giữ nguyên</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="capture-part">Phân vùng Windows nguồn</Label>
              {(() => {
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
                if (scanned.length === 0 && disks.length === 0) {
                  return (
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
                  );
                }
                const selectedValue = captureManualPart ? "__manual__" : captureSourcePart;
                const selectedObj = scanned.find((p) => p.path === captureSourcePart);
                const selectedDisk = disks.find((d) => d.path === captureSourcePart);
                return (
                  <div className="space-y-2">
                    <Select
                      value={selectedValue}
                      onValueChange={(v) => {
                        if (v === "__manual__") {
                          setCaptureManualPart(true);
                          setCaptureSourcePart("");
                        } else if (v) {
                          setCaptureManualPart(false);
                          setCaptureSourcePart(v);
                        }
                      }}
                    >
                      <SelectTrigger size="sm" id="capture-part">
                        <SelectValue>
                          {captureManualPart
                            ? "Nhập tay đường dẫn phân vùng..."
                            : selectedDisk
                              ? `Toàn bộ ổ đĩa ${selectedDisk.path} (tất cả phân vùng)`
                              : selectedObj
                                ? formatPart(selectedObj)
                                : "Chọn phân vùng nguồn"}
                        </SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        {disks.map((d) => (
                          <SelectItem key={`disk-${d.path}`} value={d.path}>
                            {`Toàn bộ ổ đĩa ${d.path} (${formatBytes(d.size_bytes)} · tất cả phân vùng)`}
                          </SelectItem>
                        ))}
                        {scanned.map((p) => (
                          <SelectItem key={p.path} value={p.path}>
                            {formatPart(p)}
                          </SelectItem>
                        ))}
                        <SelectItem value="__manual__">Nhập tay đường dẫn phân vùng...</SelectItem>
                      </SelectContent>
                    </Select>
                    {captureManualPart && (
                      <Input
                        value={captureSourcePart}
                        onChange={(e) => setCaptureSourcePart(e.target.value)}
                        placeholder="vd: /dev/sda3 hoặc /dev/nvme0n1p3"
                      />
                    )}
                  </div>
                );
              })()}
            </div>
            {onAutoShareCapturesSMB && !snapshot.smb_detection?.captures_detected_url && (
              <div className="flex items-center justify-between rounded-md border border-border bg-muted/40 px-3 py-2 text-xs">
                <span className="text-muted-foreground">Cần SMB share ghi <code>captures/</code> trên server</span>
                <Button size="sm" variant="outline" onClick={onAutoShareCapturesSMB}>
                  Tạo share captures/
                </Button>
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setCaptureClient(null)}>Hủy</Button>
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
                setCaptureClient(null);
              }}
            >
              Bắt đầu Capture
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
  );
}

import { useState } from "react";
import { Download, HardDrive, Loader2 } from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/index";
import { apiRequest, formatBytes } from "@/lib/api";
import type { ImageFile, PluginStatus } from "@/types/api";

interface TeraByteDownloadResponse {
  ok: boolean;
  binary_path: string;
  size_bytes: number;
  source_entry: string;
  used_range: boolean;
}

interface PXEImagesTabProps {
  images: ImageFile[];
  plugins: PluginStatus[];
  selectedImageName: string;
  onRefresh?: () => Promise<void> | void;
}

export function PXEImagesTab({
  images,
  plugins,
  selectedImageName,
  onRefresh,
}: PXEImagesTabProps) {
  const [downloadingTB, setDownloadingTB] = useState(false);
  const [tbMessage, setTbMessage] = useState<{ kind: "ok" | "err"; text: string } | null>(null);

  async function handleDownloadTeraByte() {
    setDownloadingTB(true);
    setTbMessage(null);
    try {
      const res = await apiRequest<TeraByteDownloadResponse>("/api/plugins/terabyte/download", {
        method: "POST",
      });
      setTbMessage({
        kind: "ok",
        text: `Đã tải ${res.binary_path} (${formatBytes(res.size_bytes)}) từ ${res.source_entry}.`,
      });
      await onRefresh?.();
    } catch (err) {
      setTbMessage({
        kind: "err",
        text: err instanceof Error ? err.message : "Tải plugin TeraByte thất bại.",
      });
    } finally {
      setDownloadingTB(false);
    }
  }

  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <HardDrive className="size-4" />
            Kho ảnh hệ điều hành (images/)
          </CardTitle>
          <CardDescription>
            Chép file <code>.wim</code>, <code>.esd</code>, <code>.img.zst</code> hoặc{" "}
            <code>.tbi</code> vào thư mục <code>images/</code> trên Server.
          </CardDescription>
        </CardHeader>
        <CardContent className="divide-y divide-border">
          {images.length === 0 ? (
            <div className="py-6 text-center text-sm text-muted-foreground">
              Chưa có file ảnh nào trong thư mục <code>images/</code>.
            </div>
          ) : (
            images.map((img) => (
              <div key={img.name} className="flex items-center justify-between py-2.5 text-sm">
                <div>
                  <div className="font-mono text-xs font-medium">{img.name}</div>
                  <div className="text-xs text-muted-foreground">
                    {formatBytes(img.size_bytes)} · Engine: {img.engine}
                  </div>
                </div>
                <Badge variant={selectedImageName === img.name ? "default" : "outline"}>
                  {selectedImageName === img.name ? "Đang chọn" : img.engine}
                </Badge>
              </div>
            ))
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="text-base">Engine bung ảnh (Tích hợp, Plugin)</CardTitle>
          <CardDescription>
            Trạng thái các engine sẵn có trên máy chủ PXE (plugin lưu tại{" "}
            <code>custom/plugins/</code>).
          </CardDescription>
        </CardHeader>
        <CardContent className="divide-y divide-border">
          {plugins.map((pl) => (
            <div key={pl.engine} className="space-y-1.5 py-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-sm font-medium">{pl.display_name}</span>
                <div className="flex items-center gap-2">
                  {pl.engine === "terabyte" && (
                    <Button
                      size="sm"
                      variant={pl.available ? "outline" : "default"}
                      disabled={downloadingTB}
                      onClick={handleDownloadTeraByte}
                    >
                      {downloadingTB ? (
                        <Loader2 className="mr-1.5 size-3.5 animate-spin" />
                      ) : (
                        <Download className="mr-1.5 size-3.5" />
                      )}
                      {downloadingTB
                        ? "Đang tải..."
                        : pl.available
                          ? "Tải lại"
                          : "Tải tự động"}
                    </Button>
                  )}
                  <Badge variant={pl.available ? "default" : "secondary"}>
                    {pl.available ? "Sẵn sàng" : "Thiếu binary"}
                  </Badge>
                </div>
              </div>
              {pl.notes && <p className="text-xs text-muted-foreground">{pl.notes}</p>}
              {pl.engine === "terabyte" && tbMessage && (
                <p
                  className={
                    tbMessage.kind === "ok"
                      ? "text-xs text-emerald-600 dark:text-emerald-400"
                      : "text-xs text-destructive"
                  }
                >
                  {tbMessage.text}
                </p>
              )}
            </div>
          ))}
        </CardContent>
      </Card>
    </div>
  );
}

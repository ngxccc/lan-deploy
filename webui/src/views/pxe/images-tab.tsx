import { useRef, useState } from "react";
import { Disc3, ExternalLink, HardDrive, Loader2, Upload } from "lucide-react";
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
  winpeISOs?: string[];
  selectedImageName: string;
  onRefresh?: () => Promise<void> | void;
}

export function PXEImagesTab({
  images,
  plugins,
  winpeISOs = [],
  selectedImageName,
  onRefresh,
}: PXEImagesTabProps) {
  const [importingTB, setImportingTB] = useState(false);
  const [tbMessage, setTbMessage] = useState<{ kind: "ok" | "err"; text: string } | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  async function handleImportTeraByte(file: File) {
    setImportingTB(true);
    setTbMessage(null);
    try {
      const form = new FormData();
      form.append("file", file);
      const res = await apiRequest<TeraByteDownloadResponse>("/api/plugins/terabyte/import", {
        method: "POST",
        body: form,
      });
      setTbMessage({
        kind: "ok",
        text: `Đã import ${res.binary_path} (${formatBytes(res.size_bytes)}) từ ${res.source_entry}.`,
      });
      await onRefresh?.();
    } catch (err) {
      setTbMessage({
        kind: "err",
        text: err instanceof Error ? err.message : "Import plugin TeraByte thất bại.",
      });
    } finally {
      setImportingTB(false);
      if (fileInputRef.current) fileInputRef.current.value = "";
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
                    <>
                      <input
                        ref={fileInputRef}
                        type="file"
                        accept=".zip,imagel,*"
                        className="hidden"
                        onChange={(e) => {
                          const file = e.target.files?.[0];
                          if (file) void handleImportTeraByte(file);
                        }}
                      />
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() =>
                          window.open(
                            "https://www.terabyteunlimited.com/downloads/",
                            "_blank",
                            "noopener,noreferrer"
                          )
                        }
                      >
                        <ExternalLink className="mr-1.5 size-3.5" />
                        Mở trang tải
                      </Button>
                      <Button
                        size="sm"
                        variant={pl.available ? "outline" : "default"}
                        disabled={importingTB}
                        onClick={() => fileInputRef.current?.click()}
                      >
                        {importingTB ? (
                          <Loader2 className="mr-1.5 size-3.5 animate-spin" />
                        ) : (
                          <Upload className="mr-1.5 size-3.5" />
                        )}
                        {importingTB
                          ? "Đang import..."
                          : pl.available
                            ? "Import lại"
                            : "Import .zip / imagel"}
                      </Button>
                    </>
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
      <Card className="lg:col-span-2">
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <Disc3 className="size-4" />
            WinPE ISO cứu hộ / cài Windows (custom/winpe/)
          </CardTitle>
          <CardDescription>
            Chép file <code>.iso</code> WinPE hoặc bộ cài Windows vào thư mục{" "}
            <code>custom/winpe/</code> — máy trạm UEFI và Legacy BIOS sẽ tự hiện mục boot trên menu PXE.
          </CardDescription>
        </CardHeader>
        <CardContent className="divide-y divide-border">
          {winpeISOs.length === 0 ? (
            <div className="py-5 text-center text-sm text-muted-foreground">
              Chưa có file <code>.iso</code> nào trong thư mục <code>custom/winpe/</code>.
            </div>
          ) : (
            winpeISOs.map((iso) => (
              <div key={iso} className="flex items-center justify-between py-2.5 text-sm">
                <span className="font-mono text-xs font-medium">{iso}</span>
                <Badge variant="outline">Sẵn sàng trên PXE Menu (UEFI + BIOS)</Badge>
              </div>
            ))
          )}
        </CardContent>
      </Card>
    </div>
  );
}

import { HardDrive } from "lucide-react";
import {
  Badge,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/index";
import { formatBytes } from "@/lib/api";
import type { ImageFile, PluginStatus } from "@/types/api";

interface PXEImagesTabProps {
  images: ImageFile[];
  plugins: PluginStatus[];
  selectedImageName: string;
}

export function PXEImagesTab({
  images,
  plugins,
  selectedImageName,
}: PXEImagesTabProps) {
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
          <CardTitle className="text-base">Engine bung ảnh (Built-in &amp; Plugin)</CardTitle>
          <CardDescription>Trạng thái các engine sẵn có trên máy chủ PXE.</CardDescription>
        </CardHeader>
        <CardContent className="divide-y divide-border">
          {plugins.map((pl) => (
            <div key={pl.engine} className="space-y-1 py-2.5">
              <div className="flex items-center justify-between">
                <span className="text-sm font-medium">{pl.display_name}</span>
                <Badge variant={pl.available ? "default" : "secondary"}>
                  {pl.available ? "Sẵn sàng" : "Thiếu binary"}
                </Badge>
              </div>
              {pl.notes && <p className="text-xs text-muted-foreground">{pl.notes}</p>}
            </div>
          ))}
        </CardContent>
      </Card>
    </div>
  );
}

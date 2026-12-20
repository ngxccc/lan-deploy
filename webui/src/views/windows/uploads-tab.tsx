import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Archive,
  Copy,
  Download,
  ExternalLink,
  RefreshCw,
  Trash2,
  Upload,
} from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Input,
  toast,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { formatBytes } from "@/lib/api";
import { runServerAction, serverClient } from "@/lib/server-client";
import type { UploadedFile } from "@/types/api";

interface UploadsTabProps {
  serverIP?: string;
  httpPort?: number;
}

const SOURCE_LABELS: Record<string, { label: string; variant: "default" | "secondary" | "outline" }> = {
  winagent: { label: "Agent", variant: "default" },
  web: { label: "Web /upload", variant: "secondary" },
  cli: { label: "CLI / curl", variant: "outline" },
};

export function UploadsTab({ serverIP, httpPort }: UploadsTabProps) {
  const [items, setItems] = useState<UploadedFile[]>([]);
  const [totalBytes, setTotalBytes] = useState(0);
  const [uploadURL, setUploadURL] = useState("");
  const [uploadsDir, setUploadsDir] = useState("");
  const [loading, setLoading] = useState(false);
  const [query, setQuery] = useState("");

  const fallbackURL = useMemo(() => {
    if (uploadURL) return uploadURL;
    if (typeof window !== "undefined" && window.location?.origin) {
      return `${window.location.origin}/upload`;
    }
    if (serverIP && httpPort) {
      return `http://${serverIP}:${httpPort}/upload`;
    }
    return "/upload";
  }, [uploadURL, serverIP, httpPort]);

  const loadUploads = useCallback(async () => {
    setLoading(true);
    try {
      const res = await serverClient.listUploads();
      setItems(res.items ?? []);
      setTotalBytes(res.total_bytes ?? 0);
      if (res.upload_url) setUploadURL(res.upload_url);
      if (res.uploads_dir) setUploadsDir(res.uploads_dir);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Không thể tải danh sách file đã nhận");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadUploads();
  }, [loadUploads]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return items;
    return items.filter((it) =>
      [it.filename, it.sender, it.hostname, it.client_ip, it.note, it.source]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q))
    );
  }, [items, query]);

  async function copyText(text: string, label: string) {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(`Đã sao chép ${label}`);
    } catch {
      toast.error("Trình duyệt không cho phép sao chép tự động");
    }
  }

  async function handleDelete(item: UploadedFile) {
    if (!window.confirm(`Xóa tệp "${item.filename}" khỏi Server?`)) return;
    await runServerAction(() => serverClient.deleteUpload(item.id), {
      successMessage: `Đã xóa ${item.filename}`,
      errorMessage: "Không thể xóa tệp",
      onSuccess: () => void loadUploads(),
    });
  }

  async function handleClearAll() {
    if (items.length === 0) return;
    if (!window.confirm(`Xóa toàn bộ ${items.length} tệp đã nhận khỏi Server?`)) return;
    await runServerAction(() => serverClient.clearUploads(), {
      successMessage: (res) => `Đã xóa ${res.removed} tệp`,
      errorMessage: "Không thể dọn sạch tệp tải lên",
      onSuccess: () => void loadUploads(),
    });
  }

  const archiveHref = query.trim()
    ? `/api/uploads/archive?q=${encodeURIComponent(query.trim())}`
    : "/api/uploads/archive";

  const curlCmd = `curl -F "sender=May01" -F "file=@duong-dan-file.zip" ${fallbackURL.replace(/\/upload$/, "/api/uploads")}`;

  return (
    <div className="space-y-4">
      <Card>
        <CardHeader className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
          <div>
            <CardTitle className="text-base">Trang nộp file từ máy trạm (không cần đăng nhập)</CardTitle>
            <CardDescription>
              Mở địa chỉ dưới đây trên bất kỳ máy nào trong phòng LAN để kéo thả gửi file về Server, hoặc dùng lệnh <code>curl</code> từ CMD / PowerShell / WinPE.
            </CardDescription>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              variant="outline"
              onClick={() => copyText(fallbackURL, "đường dẫn /upload")}
            >
              <Copy className="mr-1.5 size-3.5" />
              Sao chép link
            </Button>
            <Button
              size="sm"
              onClick={() => window.open(fallbackURL, "_blank", "noopener,noreferrer")}
            >
              <ExternalLink className="mr-1.5 size-3.5" />
              Mở trang gửi file
            </Button>
          </div>
        </CardHeader>
        <CardContent className="space-y-2 text-xs">
          <div className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-muted/30 px-3 py-2 font-mono">
            <Upload className="size-3.5 text-muted-foreground" />
            <span className="break-all font-medium">{fallbackURL}</span>
          </div>
          <div className="flex flex-col gap-1.5 sm:flex-row sm:items-center sm:justify-between rounded-md border border-border bg-muted/20 px-3 py-2">
            <code className="break-all text-muted-foreground">{curlCmd}</code>
            <Button
              size="sm"
              variant="ghost"
              className="h-7 shrink-0 px-2 text-xs"
              onClick={() => copyText(curlCmd, "lệnh curl")}
            >
              <Copy className="mr-1 size-3" />
              Copy curl
            </Button>
          </div>
          {uploadsDir && (
            <p className="text-muted-foreground">
              Thư mục lưu trên Server: <code className="font-mono">{uploadsDir}</code>
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div>
            <CardTitle className="text-base">
              File đã nhận từ máy trạm ({items.length} tệp · {formatBytes(totalBytes)})
            </CardTitle>
            <CardDescription>
              Bao gồm cả file do Server chủ động thu qua Windows Agent lẫn file máy trạm tự gửi lên.
            </CardDescription>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" variant="outline" disabled={loading} onClick={() => void loadUploads()}>
              <RefreshCw className={`mr-1.5 size-3.5 ${loading ? "animate-spin" : ""}`} />
              Làm mới
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={filtered.length === 0}
              onClick={() => {
                window.location.href = archiveHref;
              }}
            >
              <Archive className="mr-1.5 size-3.5" />
              Tải tất cả (.zip)
            </Button>
            <Button
              size="sm"
              variant="destructive"
              disabled={items.length === 0}
              onClick={handleClearAll}
            >
              <Trash2 className="mr-1.5 size-3.5" />
              Xóa tất cả
            </Button>
          </div>
        </CardHeader>
        <CardContent className="space-y-3">
          {items.length > 0 && (
            <Input
              placeholder="Lọc theo tên file, tên máy, IP, người gửi hoặc ghi chú..."
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              className="max-w-md"
            />
          )}

          {filtered.length === 0 ? (
            <EmptyState>
              {items.length === 0
                ? "Chưa có tệp nào được gửi về Server. Hãy dùng mục Thu file ở tab Máy đang Online hoặc mở trang /upload trên máy trạm."
                : "Không tìm thấy tệp nào khớp với từ khóa lọc."}
            </EmptyState>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead>
                  <tr className="border-b border-border text-xs text-muted-foreground">
                    <th className="py-2 pr-3">Tên tệp</th>
                    <th className="py-2 pr-3">Nguồn</th>
                    <th className="py-2 pr-3">Máy / Người gửi</th>
                    <th className="py-2 pr-3">Ghi chú</th>
                    <th className="py-2 pr-3">Dung lượng</th>
                    <th className="py-2 pr-3">Thời gian</th>
                    <th className="py-2 text-right">Thao tác</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {filtered.map((it) => {
                    const srcMeta = SOURCE_LABELS[it.source || ""] ?? {
                      label: it.source || "Client",
                      variant: "outline" as const,
                    };
                    const timeStr = it.uploaded_at
                      ? new Date(it.uploaded_at).toLocaleString("vi-VN")
                      : "--";
                    return (
                      <tr key={it.id} className="hover:bg-muted/30">
                        <td className="py-2.5 pr-3">
                          <div className="max-w-xs truncate font-mono text-xs font-medium" title={it.filename}>
                            {it.filename}
                          </div>
                          {it.sha256 && (
                            <div className="font-mono text-[11px] text-muted-foreground" title={`SHA-256: ${it.sha256}`}>
                              sha256: {it.sha256.slice(0, 12)}…
                            </div>
                          )}
                        </td>
                        <td className="py-2.5 pr-3">
                          <Badge variant={srcMeta.variant} className="text-[11px]">
                            {srcMeta.label}
                          </Badge>
                        </td>
                        <td className="py-2.5 pr-3">
                          <div className="text-xs font-medium">
                            {it.sender || it.hostname || it.client_ip || "--"}
                          </div>
                          {(it.client_ip || it.hostname) && (
                            <div className="font-mono text-[11px] text-muted-foreground">
                              {[it.hostname, it.client_ip].filter(Boolean).join(" · ")}
                            </div>
                          )}
                        </td>
                        <td className="max-w-xs py-2.5 pr-3 text-xs text-muted-foreground break-words">
                          {it.note || "--"}
                        </td>
                        <td className="py-2.5 pr-3 font-mono text-xs whitespace-nowrap">
                          {formatBytes(it.size_bytes)}
                        </td>
                        <td className="py-2.5 pr-3 text-xs text-muted-foreground whitespace-nowrap">
                          {timeStr}
                        </td>
                        <td className="py-2.5 text-right whitespace-nowrap">
                          <div className="inline-flex items-center gap-1">
                            <Button
                              size="sm"
                              variant="outline"
                              onClick={() => {
                                window.location.href = `/api/uploads/${encodeURIComponent(it.id)}`;
                              }}
                            >
                              <Download className="mr-1 size-3.5" />
                              Tải
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              onClick={() => handleDelete(it)}
                            >
                              <Trash2 className="size-3.5 text-destructive" />
                            </Button>
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

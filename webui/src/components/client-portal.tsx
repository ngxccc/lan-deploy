import { useState, type FormEvent } from "react";
import { Download, Lock, Monitor } from "lucide-react";
import {
  Alert,
  AlertDescription,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Input,
  Separator,
} from "@/index";
import { ScriptDownloadGrid } from "@/components/script-download-grid";

interface ClientPortalProps {
  office365Ready?: boolean;
  onLoginSuccess: (isLoopback: boolean) => void;
}

export function ClientPortal({ office365Ready = false, onLoginSuccess }: ClientPortalProps) {
  const [pin, setPin] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmed = pin.trim();
    if (!trimmed) return;
    setSubmitting(true);
    setError("");
    try {
      const res = await fetch("/api/auth/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ pin: trimmed }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      setPin("");
      onLoginSuccess(Boolean(data.is_loopback));
    } catch (err) {
      setError(err instanceof Error ? err.message : "Đăng nhập thất bại");
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center bg-background p-4 sm:p-6">
      <Card className="w-full max-w-xl border-border/80 shadow-lg">
        <CardHeader className="space-y-2">
          <div className="flex items-center gap-3">
            <div className="flex size-10 items-center justify-center rounded-lg bg-primary text-primary-foreground">
              <Monitor className="size-5" />
            </div>
            <div>
              <CardTitle className="text-xl">LAN Deploy — Cổng máy trạm</CardTitle>
              <CardDescription>
                Tải công cụ cài đặt, sửa mạng LAN cho máy Windows. Chức năng quản trị đã được bảo vệ.
              </CardDescription>
            </div>
          </div>
        </CardHeader>

        <CardContent className="space-y-6">
          <div className="space-y-3">
            <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
              <Download className="size-3.5" />
              Tải script cho máy Windows
            </div>
            <ScriptDownloadGrid variant="compact" office365Ready={office365Ready} />
          </div>

          <Separator />

          <div className="space-y-3">
            <div className="flex items-center gap-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
              <Lock className="size-3.5" />
              Đăng nhập Quản trị viên (Admin)
            </div>
            <form onSubmit={handleSubmit} className="flex flex-col gap-2.5 sm:flex-row">
              <Input
                type="password"
                inputMode="numeric"
                autoComplete="current-password"
                placeholder="Nhập mã PIN Admin..."
                value={pin}
                onChange={(e) => setPin(e.target.value)}
                required
                className="flex-1"
              />
              <Button type="submit" disabled={submitting}>
                {submitting ? "Đang kiểm tra..." : "Đăng nhập"}
              </Button>
            </form>
            {error && (
              <Alert variant="destructive">
                <AlertDescription>{error}</AlertDescription>
              </Alert>
            )}
            <p className="text-xs text-muted-foreground">
              Truy cập trực tiếp trên máy chủ tự động có quyền Admin. Mã PIN khởi tạo lần đầu được in trong{" "}
              <code className="rounded bg-muted px-1 py-0.5 font-mono text-[11px]">Console Server</code> và có thể đổi trong mục Hệ thống.
            </p>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}

import { useState, type FormEvent } from "react";
import { Download, Lock, Monitor, ShieldCheck, Wrench } from "lucide-react";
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

interface ClientPortalProps {
  onLoginSuccess: (isLoopback: boolean) => void;
}

export function ClientPortal({ onLoginSuccess }: ClientPortalProps) {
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
                Tải công cụ cài đặt &amp; sửa mạng LAN cho máy Windows. Chức năng quản trị đã được bảo vệ.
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
            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
              <a
                href="/win/install-agent.cmd"
                download
                className="inline-flex h-10 items-center justify-center gap-2 rounded-md bg-primary px-4 text-sm font-medium text-primary-foreground transition hover:bg-primary/90"
              >
                <ShieldCheck className="size-4" />
                Cài Agent + Tự sửa LAN (.cmd)
              </a>
              <a
                href="/lan/fix.cmd"
                download
                className="inline-flex h-10 items-center justify-center gap-2 rounded-md border border-border bg-background px-4 text-sm font-medium text-foreground transition hover:bg-accent"
              >
                <Wrench className="size-4" />
                Sửa mạng LAN / Firewall (.cmd)
              </a>
              <a
                href="/win/run.cmd"
                download
                className="inline-flex h-10 items-center justify-center gap-2 rounded-md border border-border bg-background px-4 text-sm font-medium text-foreground transition hover:bg-accent"
              >
                <Download className="size-4" />
                Chạy Post-Install 1 lần (.cmd)
              </a>
              <a
                href="/win/uninstall-agent.cmd"
                download
                className="inline-flex h-10 items-center justify-center gap-2 rounded-md border border-border bg-background px-4 text-sm font-medium text-foreground transition hover:bg-accent"
              >
                <Download className="size-4" />
                Gỡ cài đặt Agent (.cmd)
              </a>
            </div>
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

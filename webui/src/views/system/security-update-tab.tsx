import { useEffect, useRef, useState } from "react";
import { CheckCircle2, ChevronDown, ChevronRight, Download, KeyRound, RefreshCw } from "lucide-react";
import {
  Alert,
  AlertDescription,
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
  Input,
  Label,
  toast,
} from "@/index";
import { formatBytes } from "@/lib/api";
import { runServerAction, serverClient } from "@/lib/server-client";
import type { ServerSnapshot } from "@/types/api";

interface SecurityUpdateTabProps {
  snapshot: ServerSnapshot;
  onRefreshSnapshot: () => void;
}

export function SecurityUpdateTab({ snapshot, onRefreshSnapshot }: SecurityUpdateTabProps) {
  const upd = snapshot.server_update;
  const [newPin, setNewPin] = useState("");
  const [pinSaving, setPinSaving] = useState(false);
  const [checkingUpd, setCheckingUpd] = useState(false);
  const [applyingUpd, setApplyingUpd] = useState(false);
  const [restartingUpd, setRestartingUpd] = useState(false);
  const [showAllComponents, setShowAllComponents] = useState(false);
  const restartTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (restartTimerRef.current !== null) {
        window.clearTimeout(restartTimerRef.current);
      }
    };
  }, []);

  function waitForRestartAndReload() {
    setRestartingUpd(true);
    const deadline = Date.now() + 45_000;
    const poll = async () => {
      if (Date.now() > deadline) {
        setRestartingUpd(false);
        toast.error(
          "Không kết nối lại được sau khi khởi động lại. Vui lòng mở lại LAN Deploy thủ công."
        );
        return;
      }
      try {
        const res = await fetch("/api/auth/status", { cache: "no-store" });
        if (res.ok) {
          window.location.reload();
          return;
        }
      } catch {
        // WHY: server process is mid-restart; retry until deadline.
      }
      restartTimerRef.current = window.setTimeout(poll, 1000);
    };
    restartTimerRef.current = window.setTimeout(poll, 1500);
  }

  async function handleSavePin() {
    const trimmed = newPin.trim();
    if (trimmed.length < 4 || trimmed.length > 64) {
      toast.error("Mã PIN Admin phải dài từ 4 đến 64 ký tự");
      return;
    }
    setPinSaving(true);
    await runServerAction(
      () =>
        serverClient.saveConfig({
          ...snapshot.config,
          admin_pin: trimmed,
        }),
      {
        successMessage: "Đã cập nhật mã PIN Admin (các phiên LAN cũ đã được đăng xuất)",
        errorMessage: "Không thể đổi mã PIN",
        onSuccess: () => {
          setNewPin("");
          onRefreshSnapshot();
        },
        onFinally: () => setPinSaving(false),
      }
    );
  }

  async function handleCheckUpdate() {
    setCheckingUpd(true);
    await runServerAction(() => serverClient.checkServerUpdate(), {
      successMessage: (st) => st?.message || "Đã kiểm tra bản phát hành mới nhất trên GitHub",
      errorMessage: "Lỗi kiểm tra cập nhật",
      onSuccess: onRefreshSnapshot,
      onFinally: () => setCheckingUpd(false),
    });
  }

  async function handleApplyUpdate() {
    if (
      !window.confirm(
        "Áp dụng bản cập nhật Server ngay bây giờ? Nếu file thực thi thay đổi, server sẽ tự khởi động lại."
      )
    ) {
      return;
    }
    setApplyingUpd(true);
    await runServerAction(() => serverClient.applyServerUpdate(), {
      successMessage: (st) =>
        st?.message ||
        (st?.restart_required
          ? "Cập nhật thành công. Server đang tự khởi động lại..."
          : "Đã cập nhật thành công"),
      errorMessage: "Lỗi cập nhật Server",
      onSuccess: (st) => {
        if (st?.restart_required) {
          waitForRestartAndReload();
        } else {
          onRefreshSnapshot();
        }
      },
      onFinally: () => setApplyingUpd(false),
    });
  }

  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base">
            <KeyRound className="size-4" />
            Mã PIN Quản trị từ xa (LAN)
          </CardTitle>
          <CardDescription>
            Truy cập trên chính máy chủ tự động vào thẳng Admin. Các máy khác trên LAN chỉ thấy Cổng tải script cho tới khi đăng nhập bằng mã PIN này.
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-3">
          <div className="space-y-1.5">
            <Label htmlFor="sys-admin-pin">Đặt mã PIN Admin mới (4–64 ký tự)</Label>
            <div className="flex gap-2">
              <Input
                id="sys-admin-pin"
                type="password"
                autoComplete="new-password"
                placeholder="Nhập mã PIN mới..."
                value={newPin}
                onChange={(e) => setNewPin(e.target.value)}
              />
              <Button onClick={handleSavePin} disabled={pinSaving || !newPin.trim()}>
                {pinSaving ? "Đang lưu..." : "Đổi PIN"}
              </Button>
            </div>
          </div>
          <p className="text-xs text-muted-foreground">
            Sau khi đổi PIN, tất cả phiên đăng nhập Admin từ các máy khác trên LAN sẽ tự động bị đăng xuất.
          </p>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <div className="flex items-center justify-between">
            <CardTitle className="flex items-center gap-2 text-base">
              <Download className="size-4" />
              Cập nhật LAN Deploy Server
            </CardTitle>
            <Badge
              variant={upd?.restart_required || upd?.update_available ? "default" : "secondary"}
            >
              {restartingUpd
                ? "Đang khởi động lại..."
                : upd?.restart_required
                  ? "Cần khởi động lại"
                  : upd?.state === "checking"
                    ? "Đang kiểm tra..."
                    : upd?.state === "updating"
                      ? "Đang cập nhật..."
                      : upd?.state === "error"
                        ? "Lỗi kiểm tra"
                        : upd?.update_available
                          ? "Có bản cập nhật mới"
                          : upd?.state === "up_to_date" || upd?.state === "updated"
                            ? "Đang ở bản mới nhất"
                            : "Chưa kiểm tra"}
            </Badge>
          </div>
          <CardDescription>
            Phiên bản hiện tại: <code className="font-mono">{upd?.current_version || "--"}</code>
            {upd?.release_name ? (
              <>
                {" · Mới nhất: "}
                {upd.release_url ? (
                  <a
                    href={upd.release_url}
                    target="_blank"
                    rel="noreferrer"
                    className="underline underline-offset-2 hover:text-foreground"
                  >
                    {upd.release_name}
                  </a>
                ) : (
                  upd.release_name
                )}
              </>
            ) : null}
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-3">
          {upd?.last_error && (
            <Alert variant="destructive">
              <AlertDescription>{upd.last_error}</AlertDescription>
            </Alert>
          )}

          {upd?.message && !upd?.last_error && (
            <Alert>
              <AlertDescription>{upd.message}</AlertDescription>
            </Alert>
          )}

          {upd?.components && upd.components.length > 0 && (() => {
            const total = upd.components.length;
            const changed = upd.components.filter(
              (comp) => comp.update_available || comp.missing_locally || comp.updated
            );
            const matchedCount = upd.components.filter(
              (comp) => !comp.update_available && !comp.missing_locally
            ).length;
            const visible = showAllComponents ? upd.components : changed;

            return (
              <div className="space-y-2 border-t border-border pt-2.5 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="flex items-center gap-1.5 text-muted-foreground">
                    <CheckCircle2 className="size-3.5 text-emerald-500" />
                    {matchedCount}/{total} tệp khớp SHA256
                  </span>
                  <button
                    type="button"
                    onClick={() => setShowAllComponents((v) => !v)}
                    className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground"
                  >
                    {showAllComponents ? (
                      <>
                        <ChevronDown className="size-3.5" />
                        Thu gọn
                      </>
                    ) : (
                      <>
                        <ChevronRight className="size-3.5" />
                        Xem chi tiết
                      </>
                    )}
                  </button>
                </div>

                {visible.length > 0 && (
                  <div className="divide-y divide-border/60 border-t border-border/60 pt-1">
                    {visible.map((comp) => (
                      <div key={comp.name} className="flex items-center justify-between gap-2 py-1.5">
                        <span className="font-mono">{comp.target_rel_path || comp.name}</span>
                        <Badge
                          variant={
                            comp.update_available ? "default" : comp.updated ? "secondary" : "outline"
                          }
                          className="text-[11px]"
                        >
                          {comp.update_available
                            ? comp.missing_locally
                              ? "Thiếu tệp"
                              : "Cần cập nhật"
                            : comp.updated
                              ? "Đã cập nhật"
                              : "Khớp SHA256"}
                        </Badge>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            );
          })()}

          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              onClick={handleCheckUpdate}
              disabled={checkingUpd || applyingUpd || restartingUpd}
            >
              <RefreshCw className={`mr-1.5 size-4 ${checkingUpd ? "animate-spin" : ""}`} />
              {checkingUpd ? "Đang kiểm tra..." : "Kiểm tra bản mới"}
            </Button>
            {upd?.update_available && (
              <Button onClick={handleApplyUpdate} disabled={applyingUpd || restartingUpd}>
                <CheckCircle2 className="mr-1.5 size-4" />
                {applyingUpd
                  ? "Đang cập nhật..."
                  : `Cập nhật ngay (${formatBytes(
                      (upd.components ?? [])
                        .filter((c) => c.update_available)
                        .reduce((sum, c) => sum + (c.size_bytes ?? 0), 0) ||
                        upd.asset_size_bytes
                    )})`}
              </Button>
            )}
          </div>
          <p className="text-xs text-muted-foreground">
            Sau khi Server cập nhật xong, các máy Windows Online đang rảnh sẽ tự động cập nhật Agent theo bản mới (không cần cài tay).
          </p>
        </CardContent>
      </Card>
    </div>
  );
}

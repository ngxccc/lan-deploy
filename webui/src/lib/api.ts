import type { BuiltinTaskSpec, ServerSnapshot } from "@/types/api";

export async function apiRequest<T = unknown>(
  url: string,
  options?: RequestInit
): Promise<T> {
  const res = await fetch(url, {
    ...options,
    headers: {
      ...(options?.body && !(options.body instanceof FormData)
        ? { "Content-Type": "application/json" }
        : {}),
      ...(options?.headers ?? {}),
    },
  });
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = text;
    }
  }
  if (!res.ok) {
    const msg =
      typeof data === "object" && data !== null && "error" in data
        ? String((data as { error?: unknown }).error)
        : `HTTP ${res.status}`;
    throw new Error(msg);
  }
  return data as T;
}

export function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0 || !Number.isFinite(bytes)) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let idx = 0;
  let val = bytes;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`;
}

export function formatRAM(bytes?: number): string {
  if (!bytes || bytes <= 0) return "--";
  return `${(bytes / 1024 ** 3).toFixed(1)} GB`;
}

export function suggestStandalonePoolForIP(ip: string): {
  start: string;
  end: string;
} {
  const parts = String(ip || "")
    .trim()
    .split(".")
    .map((n) => parseInt(n, 10));
  if (parts.length !== 4 || parts.some((n) => Number.isNaN(n) || n < 0 || n > 255)) {
    return { start: "", end: "" };
  }
  const prefix = `${parts[0]}.${parts[1]}.${parts[2]}`;
  return { start: `${prefix}.50`, end: `${prefix}.200` };
}

export function ipToNumber(ip: string): number {
  const parts = String(ip || "")
    .split(".")
    .map((n) => parseInt(n, 10));
  const [a, b, c, d] = parts;
  if (
    parts.length !== 4 ||
    a === undefined ||
    b === undefined ||
    c === undefined ||
    d === undefined ||
    parts.some((n) => Number.isNaN(n))
  ) {
    return 0;
  }
  return ((a << 24) >>> 0) + ((b << 16) >>> 0) + ((c << 8) >>> 0) + (d >>> 0);
}

export function naturalCompare(a: string, b: string): number {
  return String(a || "").localeCompare(String(b || ""), "vi", {
    numeric: true,
    sensitivity: "base",
  });
}

export interface UWFBadgeMeta {
  label: string;
  tone: "positive" | "warning" | "danger" | "muted";
}

const UNKNOWN_UWF_BADGE: UWFBadgeMeta = { label: "UWF: Chưa rõ", tone: "muted" };

export const WINAGENT_UWF_BADGES: Record<string, UWFBadgeMeta> = {
  enabled: { label: "UWF: Đang đóng băng", tone: "positive" },
  disabled: { label: "UWF: Đang mở băng", tone: "muted" },
  pending_enable: { label: "UWF: Chờ reboot (đóng băng)", tone: "warning" },
  pending_disable: { label: "UWF: Chờ reboot (mở băng)", tone: "warning" },
  not_installed: { label: "UWF: Chưa cài feature", tone: "muted" },
  unsupported: { label: "UWF: Không hỗ trợ (Home/Pro)", tone: "danger" },
  unknown: UNKNOWN_UWF_BADGE,
};

export function getUWFBadge(state?: string): UWFBadgeMeta {
  return WINAGENT_UWF_BADGES[state || ""] ?? UNKNOWN_UWF_BADGE;
}

export const UTILITY_GROUP_LABELS: Record<string, string> = {
  privacy: "Quyền riêng tư, Gỡ Bloatware",
  explorer: "Giao diện File Explorer",
  ui_input: "Giao diện, Bàn phím, Trải nghiệm",
  system: "Hệ thống, Mạng phòng máy",
};

export function groupBuiltinTasks(
  tasks: BuiltinTaskSpec[] = []
): Array<{ key: string; label: string; items: BuiltinTaskSpec[] }> {
  const buckets: Record<string, BuiltinTaskSpec[]> = {};
  for (const t of tasks) {
    const cat = t.category || "system";
    if (!buckets[cat]) buckets[cat] = [];
    buckets[cat].push(t);
  }
  const order = ["system", "privacy", "explorer", "ui_input"];
  const keys = [
    ...order.filter((k) => buckets[k]?.length),
    ...Object.keys(buckets).filter((k) => !order.includes(k)),
  ];
  return keys.map((k) => ({
    key: k,
    label: UTILITY_GROUP_LABELS[k] || k,
    items: buckets[k] ?? [],
  }));
}

export const CLIENT_STATE_LABELS: Record<
  string,
  { label: string; variant: "default" | "secondary" | "destructive" | "outline" }
> = {
  pending_approval: { label: "Chờ duyệt", variant: "secondary" },
  queued: { label: "Trong hàng đợi", variant: "secondary" },
  deploying: { label: "Đang bung ảnh", variant: "default" },
  post_deploy: { label: "Đang hoàn thiện ổ đĩa", variant: "default" },
  post_install: { label: "Đang chạy Post-Install", variant: "default" },
  completed: { label: "Hoàn tất", variant: "outline" },
  failed: { label: "Lỗi", variant: "destructive" },
  rejected: { label: "Đã từ chối", variant: "outline" },
};

export function formatDhcpMode(mode?: string): string {
  return mode === "standalone" ? "Standalone DHCP" : "ProxyDHCP";
}

export function getOnlineWinCount(
  snapshot?: Pick<ServerSnapshot, "win_agent" | "win_agents"> | null
): number {
  if (!snapshot) return 0;
  return (
    snapshot.win_agent?.online_count ??
    (snapshot.win_agents ?? []).filter((a) => a.state !== "offline").length
  );
}

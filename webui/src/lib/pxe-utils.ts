import { formatBytes } from "@/lib/api";
import type { ClientLayoutOverride, ClientStatus, DiskInfo, PostAction } from "@/types/api";

export const POST_ACTION_LABELS: Record<PostAction, string> = {
  reboot: "Khởi động lại vào Windows",
  shutdown: "Tắt máy",
  idle: "Giữ nguyên màn hình chờ",
};

export function clientLabel(
  c: Pick<ClientStatus, "id" | "display_name" | "assigned_hostname">,
  includeAssignedHostname = false
): string {
  if (c.display_name) return c.display_name;
  if (includeAssignedHostname && c.assigned_hostname) return c.assigned_hostname;
  return c.id;
}

export function resolveClientDisk(
  c: Pick<ClientStatus, "id" | "target_disk" | "registration">,
  selectedDisks: Record<string, string>
): string {
  const disks = c.registration?.disks ?? [];
  return selectedDisks[c.id] || c.target_disk || disks[0]?.path || "";
}

export function formatDiskLabel(
  d: Pick<DiskInfo, "path" | "size_bytes" | "model" | "transport" | "removable" | "part_table">,
  opts?: { includeRemovableTag?: boolean; includePartTable?: boolean }
): string {
  const model = d.model || d.transport;
  const removableTag = opts?.includeRemovableTag && d.removable ? " [USB]" : "";
  const partTable = opts?.includePartTable ? ` · ${d.part_table || "?"}` : "";
  return `${d.path} · ${formatBytes(d.size_bytes)} (${model})${partTable}${removableTag}`;
}

export function formatLayoutOverrideBadge(ov?: ClientLayoutOverride): string {
  if (!ov) return "";
  if (ov.layout_mode === "full_c") return "Chia riêng: Full C:";
  if (ov.layout_mode === "split_cd") return `Chia riêng: C: ${ov.c_size_gb || 100} GB + D:`;
  const count = ov.custom_partitions?.length || 0;
  return `Chia riêng: Tùy chỉnh (${count} ổ)`;
}

export function canApproveClient(c: Pick<ClientStatus, "state">): boolean {
  return c.state === "pending_approval" || c.state === "failed" || c.state === "rejected";
}

export function isClientActive(c: Pick<ClientStatus, "state">): boolean {
  return c.state === "deploying" || c.state === "post_deploy" || c.state === "post_install";
}

export function isClientCancellable(c: Pick<ClientStatus, "state">): boolean {
  return c.state === "queued" || isClientActive(c);
}

export function countPendingDeployClients(
  clients: Array<Pick<ClientStatus, "state" | "registration">>
): number {
  return clients.filter(
    (c) => c.state === "pending_approval" && c.registration?.mode !== "capture"
  ).length;
}

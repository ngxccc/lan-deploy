import { useEffect, useMemo, useState } from "react";
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  Download,
  FileText,
  FolderArchive,
  HardDrive,
  Layers,
  Play,
  Plus,
  Radio,
  Save,
  Settings2,
  Share2,
  Trash2,
  XCircle,
} from "lucide-react";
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
  Checkbox,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  Progress,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  toast,
} from "@/index";
import {
  apiRequest,
  CLIENT_STATE_LABELS,
  formatBytes,
  formatRAM,
  groupBuiltinTasks,
} from "@/lib/api";
import type {
  ClientStatus,
  CustomPartitionSpec,
  DeployConfig,
  LayoutMode,
  PostAction,
  ServerSnapshot,
} from "@/types/api";

interface PXEWorkflowViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  onRefreshSnapshot: () => void;
}

export function PXEWorkflowView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  onRefreshSnapshot,
}: PXEWorkflowViewProps) {
  const clients = snapshot.clients ?? [];
  const images = snapshot.images ?? [];
  const plugins = snapshot.plugins ?? [];
  const catalog = snapshot.post_install;
  const mc = snapshot.multicast;
  const isProxy = snapshot.dhcp_mode === "proxy";

  // Editable DeployConfig draft
  const [draft, setDraft] = useState<DeployConfig>(() => structuredClone(snapshot.config));
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [smbPasswordInput, setSmbPasswordInput] = useState("");
  const [clearSmbPassword, setClearSmbPassword] = useState(false);
  const [wingetCustomText, setWingetCustomText] = useState("");

  // Per-client modals & disk selection
  const [selectedDisks, setSelectedDisks] = useState<Record<string, string>>({});
  const [hwClient, setHwClient] = useState<ClientStatus | null>(null);
  const [logModalOpen, setLogModalOpen] = useState(false);
  const [logModalTitle, setLogModalTitle] = useState("");
  const [logModalText, setLogModalText] = useState("");

  useEffect(() => {
    if (!dirty) {
      setDraft(structuredClone(snapshot.config));
    }
  }, [snapshot.config, dirty]);

  const groupedUtilities = useMemo(
    () => groupBuiltinTasks(catalog?.builtin_tasks ?? []),
    [catalog?.builtin_tasks]
  );

  function patchDraft(patch: Partial<DeployConfig>) {
    setDirty(true);
    setDraft((prev) => ({ ...prev, ...patch }));
  }

  function patchPostInstall(patch: Partial<DeployConfig["post_install"]>) {
    setDirty(true);
    setDraft((prev) => ({
      ...prev,
      post_install: { ...prev.post_install, ...patch },
    }));
  }

  function toggleStringInPI(
    field: "winget_packages" | "builtin_tasks" | "scripts",
    val: string
  ) {
    const cur = draft.post_install[field] ?? [];
    const next = cur.includes(val) ? cur.filter((x) => x !== val) : [...cur, val];
    patchPostInstall({ [field]: next });
  }

  async function handleSaveConfig() {
    setSaving(true);
    try {
      const extraWinget = wingetCustomText
        .split(/[\s,;]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const mergedWinget = Array.from(
        new Set([...(draft.post_install.winget_packages ?? []), ...extraWinget])
      );

      const payload: DeployConfig = {
        ...draft,
        auto_approve: isProxy ? false : draft.auto_approve,
        smb_password: smbPasswordInput || "",
        clear_smb_password: clearSmbPassword,
        post_install: {
          ...draft.post_install,
          winget_packages: mergedWinget,
        },
      };
      await apiRequest("/api/config", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      setDirty(false);
      setSmbPasswordInput("");
      setClearSmbPassword(false);
      setWingetCustomText("");
      toast.success("Đã lưu cấu hình triển khai vào config.json");
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi lưu cấu hình");
    } finally {
      setSaving(false);
    }
  }

  async function handleApproveClient(c: ClientStatus) {
    const disk = selectedDisks[c.id] || c.target_disk || c.registration.disks?.[0]?.path || "";
    try {
      await apiRequest(`/api/clients/${encodeURIComponent(c.id)}/approve`, {
        method: "POST",
        body: JSON.stringify({ target_disk: disk }),
      });
      toast.success(`Đã duyệt bung ảnh cho ${c.display_name || c.id}`);
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Không thể duyệt máy");
    }
  }

  async function handleApproveAll() {
    const pendingCount = clients.filter((c) => c.state === "pending").length;
    if (pendingCount === 0) {
      toast.info("Không có máy PXE nào đang chờ duyệt");
      return;
    }
    if (!window.confirm(`Duyệt bung ảnh hàng loạt cho ${pendingCount} máy đang chờ? Dữ liệu trên ổ đĩa đích sẽ bị ghi đè.`)) {
      return;
    }
    try {
      await apiRequest("/api/clients/approve-all", { method: "POST" });
      toast.success(`Đã duyệt tất cả ${pendingCount} máy chờ`);
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi duyệt tất cả");
    }
  }

  async function handleClientAction(c: ClientStatus, action: "cancel" | "reject" | "multicast-kick") {
    try {
      await apiRequest(`/api/clients/${encodeURIComponent(c.id)}/${action}`, {
        method: "POST",
      });
      toast.success(`Đã thực hiện "${action}" trên ${c.display_name || c.id}`);
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `Lỗi ${action}`);
    }
  }

  async function openClientLogs(c: ClientStatus) {
    setLogModalTitle(`Nhật ký bung ảnh — ${c.display_name || c.id}`);
    setLogModalText("Đang tải nhật ký...");
    setLogModalOpen(true);
    try {
      const text = await apiRequest<string>(
        `/api/clients/${encodeURIComponent(c.id)}/logs`
      );
      setLogModalText(typeof text === "string" ? text : JSON.stringify(text, null, 2));
    } catch (err) {
      setLogModalText(`Lỗi tải log: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  async function handleAutoShareSMB() {
    try {
      const res = await apiRequest<{ smb_url?: string; message?: string }>("/api/smb/auto-share", {
        method: "POST",
      });
      toast.success(res.message || "Đã tự động chia sẻ SMB thư mục images/");
      if (res.smb_url) {
        patchDraft({ smb_share_url: res.smb_url });
      }
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi tự chia sẻ SMB");
    }
  }

  async function handleDownloadOffice365() {
    try {
      await apiRequest("/api/office365/download", { method: "POST" });
      toast.success("Đã bắt đầu tải bộ cài Office 365 (ODT) về Server...");
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi tải Office 365");
    }
  }

  async function handleMulticastAction(endpoint: string, label: string) {
    try {
      await apiRequest(endpoint, { method: "POST" });
      toast.success(label);
      onRefreshSnapshot();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi điều khiển Multicast");
    }
  }

  function addCustomPartition() {
    const cur = draft.custom_partitions ?? [];
    if (cur.length >= 4) return;
    const next: CustomPartitionSpec[] = [
      ...cur.map((p) => ({ ...p, fill_remaining: false })),
      { label: cur.length === 0 ? "Windows" : `Data${cur.length}`, size_gb: 100, fill_remaining: true, fs_type: "ntfs" },
    ];
    patchDraft({ custom_partitions: next });
  }

  function updateCustomPartition(idx: number, patch: Partial<CustomPartitionSpec>) {
    const cur = [...(draft.custom_partitions ?? [])];
    cur[idx] = { ...cur[idx], ...patch };
    patchDraft({ custom_partitions: cur });
  }

  function removeCustomPartition(idx: number) {
    const cur = (draft.custom_partitions ?? []).filter((_, i) => i !== idx);
    patchDraft({ custom_partitions: cur });
  }

  const tabValue = ["queue", "config", "postinstall", "images"].includes(activeSubtab)
    ? activeSubtab
    : "queue";

  const pendingCount = clients.filter((c) => c.state === "pending").length;

  return (
    <div className="space-y-4">
      <Tabs value={tabValue} onValueChange={onSubtabChange} className="space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <TabsList>
            <TabsTrigger value="queue">
              <Play className="mr-1.5 size-4" />
              1. Hàng đợi &amp; Triển khai ({clients.length})
            </TabsTrigger>
            <TabsTrigger value="config">
              <Settings2 className="mr-1.5 size-4" />
              2. Ảnh &amp; Phân vùng
            </TabsTrigger>
            <TabsTrigger value="postinstall">
              <Layers className="mr-1.5 size-4" />
              3. Post-Install
            </TabsTrigger>
            <TabsTrigger value="images">
              <FolderArchive className="mr-1.5 size-4" />
              4. Kho ảnh &amp; Engine ({images.length})
            </TabsTrigger>
          </TabsList>

          {dirty && (tabValue === "config" || tabValue === "postinstall") && (
            <div className="flex items-center gap-2">
              <Button
                variant="outline"
                size="sm"
                onClick={() => {
                  setDraft(structuredClone(snapshot.config));
                  setDirty(false);
                }}
              >
                Hủy thay đổi
              </Button>
              <Button size="sm" onClick={handleSaveConfig} disabled={saving}>
                <Save className="mr-1.5 size-4" />
                {saving ? "Đang lưu..." : "Lưu cấu hình"}
              </Button>
            </div>
          )}
        </div>

        {/* Sub-tab 1: PXE Queue & Deployment */}
        <TabsContent value="queue" className="space-y-4">
          {mc.active && (
            <Alert>
              <Radio className="size-4" />
              <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
                <span>
                  Đợt Multicast ({mc.image_name}): <strong>{mc.joined_clients}</strong> máy tham gia ·{" "}
                  {mc.phase === "waiting"
                    ? `Chờ thêm ${mc.wait_remaining_sec}s`
                    : `${Math.round(mc.progress_percent || 0)}% (${(mc.rate_mbps || 0).toFixed(1)} MB/s)`}
                </span>
                <div className="flex gap-2">
                  {mc.phase === "waiting" && (
                    <Button
                      size="sm"
                      onClick={() => handleMulticastAction("/api/multicast/start", "Đã phát sóng Multicast ngay")}
                    >
                      Phát sóng ngay
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant="destructive"
                    onClick={() => handleMulticastAction("/api/multicast/cancel", "Đã hủy đợt Multicast")}
                  >
                    Hủy đợt
                  </Button>
                </div>
              </AlertDescription>
            </Alert>
          )}

          <Card>
            <CardHeader className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
              <div>
                <CardTitle className="text-base">
                  Hàng đợi máy trạm PXE ({snapshot.active_slots}/{snapshot.max_slots} luồng đang chạy)
                </CardTitle>
                <CardDescription>
                  Ảnh đang chọn: <strong className="text-foreground">{snapshot.config.image_name || "Chưa chọn"}</strong> ·{" "}
                  Phân vùng: <code>{snapshot.config.layout_mode}</code> · Post-Install:{" "}
                  {snapshot.config.post_install?.enabled ? "Bật" : "Tắt"}
                </CardDescription>
              </div>
              <div className="flex flex-wrap gap-2">
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() =>
                    handleMulticastAction("/api/multicast/probe", "Đã chạy kiểm tra sẵn sàng Multicast")
                  }
                >
                  <Radio className="mr-1.5 size-3.5" />
                  Đo Multicast
                </Button>
                <Button size="sm" disabled={pendingCount === 0} onClick={handleApproveAll}>
                  <CheckCircle2 className="mr-1.5 size-4" />
                  Duyệt tất cả ({pendingCount})
                </Button>
              </div>
            </CardHeader>
            <CardContent>
              {clients.length === 0 ? (
                <div className="rounded-lg border border-dashed border-border py-10 text-center text-sm text-muted-foreground">
                  Chưa có máy trạm nào boot vào PXE. Khởi động máy trạm bằng Network Boot (F12) để máy tự đăng ký vào hàng đợi.
                </div>
              ) : (
                <div className="overflow-x-auto">
                  <table className="w-full text-left text-sm">
                    <thead>
                      <tr className="border-b border-border text-xs text-muted-foreground">
                        <th className="py-2 pr-3">Máy / MAC / IP</th>
                        <th className="py-2 pr-3">Ổ đĩa đích</th>
                        <th className="py-2 pr-3">Trạng thái &amp; Tiến độ</th>
                        <th className="py-2 text-right">Thao tác</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {clients.map((c) => {
                        const stMeta = CLIENT_STATE_LABELS[c.state] ?? {
                          label: c.state,
                          variant: "outline" as const,
                        };
                        const disks = c.registration.disks ?? [];
                        const curDisk =
                          selectedDisks[c.id] || c.target_disk || disks[0]?.path || "";
                        return (
                          <tr key={c.id} className="hover:bg-muted/30">
                            <td className="py-2.5 pr-3">
                              <div className="flex items-center gap-2">
                                <span className="font-medium">
                                  {c.display_name || c.assigned_hostname || c.id}
                                </span>
                                <Badge variant="outline" className="text-[10px]">
                                  {c.registration.firmware?.toUpperCase() || "PXE"}
                                </Badge>
                              </div>
                              <div className="font-mono text-xs text-muted-foreground">
                                {c.registration.ip} · {c.registration.mac}
                              </div>
                            </td>
                            <td className="py-2.5 pr-3">
                              {c.state === "pending" && disks.length > 0 ? (
                                <select
                                  className="h-8 max-w-[220px] rounded-md border border-input bg-background px-2 text-xs"
                                  value={curDisk}
                                  onChange={(e) =>
                                    setSelectedDisks((prev) => ({
                                      ...prev,
                                      [c.id]: e.target.value,
                                    }))
                                  }
                                >
                                  {disks.map((d) => (
                                    <option key={d.path} value={d.path}>
                                      {d.path} · {formatBytes(d.size_bytes)} ({d.model || d.transport})
                                      {d.removable ? " [USB]" : ""}
                                    </option>
                                  ))}
                                </select>
                              ) : (
                                <span className="font-mono text-xs">{c.target_disk || "--"}</span>
                              )}
                            </td>
                            <td className="py-2.5 pr-3">
                              <div className="flex items-center gap-2">
                                <Badge variant={stMeta.variant}>{stMeta.label}</Badge>
                                {c.speed_mbps > 0 && (
                                  <span className="font-mono text-xs text-muted-foreground">
                                    {c.speed_mbps.toFixed(1)} MB/s
                                  </span>
                                )}
                              </div>
                              {["deploying", "postinstall"].includes(c.state) && (
                                <div className="mt-1.5 flex items-center gap-2">
                                  <Progress
                                    value={Math.round(c.progress_percent || 0)}
                                    className="h-1.5 w-36"
                                  />
                                  <span className="font-mono text-[11px] tabular-nums">
                                    {Math.round(c.progress_percent || 0)}%
                                  </span>
                                </div>
                              )}
                              {c.current_step && (
                                <div className="mt-0.5 max-w-[260px] truncate text-xs text-muted-foreground">
                                  {c.current_step}
                                </div>
                              )}
                              {c.error_message && (
                                <div className="mt-0.5 max-w-[260px] truncate text-xs text-destructive">
                                  {c.error_message}
                                </div>
                              )}
                            </td>
                            <td className="py-2.5 text-right">
                              <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                                <Button
                                  size="sm"
                                  variant="ghost"
                                  onClick={() => setHwClient(c)}
                                  title="Xem phần cứng"
                                >
                                  <Cpu className="size-3.5" />
                                </Button>
                                {c.state === "pending" && (
                                  <Button size="sm" onClick={() => handleApproveClient(c)}>
                                    Duyệt
                                  </Button>
                                )}
                                {["deploying", "queued", "multicast_waiting"].includes(c.state) && (
                                  <Button
                                    size="sm"
                                    variant="destructive"
                                    onClick={() => handleClientAction(c, "cancel")}
                                  >
                                    <XCircle className="mr-1 size-3.5" />
                                    Hủy
                                  </Button>
                                )}
                                {c.has_postinstall_log && (
                                  <Button
                                    size="sm"
                                    variant="outline"
                                    onClick={() => openClientLogs(c)}
                                  >
                                    <FileText className="mr-1 size-3.5" />
                                    Log
                                  </Button>
                                )}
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
        </TabsContent>

        {/* Sub-tab 2: Image, Partitioning, SMB & Multicast (with Advanced Accordion) */}
        <TabsContent value="config" className="space-y-4">
          <Card>
            <CardHeader>
              <CardTitle className="text-base">Cấu hình bung ảnh &amp; chia ổ đĩa</CardTitle>
              <CardDescription>
                Chọn ảnh hệ điều hành, kiểu phân vùng và hành động sau khi bung xong.
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-5">
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                <div className="space-y-1.5">
                  <Label htmlFor="pxe-image">File ảnh hệ điều hành</Label>
                  <select
                    id="pxe-image"
                    className="flex h-9 w-full rounded-md border border-input bg-background px-3 py-1 text-sm"
                    value={draft.image_name}
                    onChange={(e) => {
                      const img = images.find((i) => i.name === e.target.value);
                      patchDraft({
                        image_name: e.target.value,
                        ...(img ? { engine: img.engine } : {}),
                      });
                    }}
                  >
                    <option value="">-- Chọn file ảnh trong images/ --</option>
                    {images.map((img) => (
                      <option key={img.name} value={img.name}>
                        {img.name} ({formatBytes(img.size_bytes)} · {img.engine})
                      </option>
                    ))}
                  </select>
                </div>

                <div className="space-y-1.5">
                  <Label htmlFor="pxe-layout">Kiểu chia phân vùng</Label>
                  <select
                    id="pxe-layout"
                    className="flex h-9 w-full rounded-md border border-input bg-background px-3 py-1 text-sm"
                    value={draft.layout_mode}
                    onChange={(e) => patchDraft({ layout_mode: e.target.value as LayoutMode })}
                  >
                    <option value="split_cd">Chia 2 ổ C: (Windows) + D: (Data)</option>
                    <option value="single_c">Gộp 1 ổ C: duy nhất (toàn bộ đĩa)</option>
                    <option value="custom">Tùy chỉnh nhiều phân vùng (1–4 ổ)</option>
                  </select>
                </div>
              </div>

              {draft.layout_mode === "split_cd" && (
                <div className="max-w-xs space-y-1.5">
                  <Label htmlFor="pxe-c-size">Dung lượng ổ C: (GB)</Label>
                  <Input
                    id="pxe-c-size"
                    type="number"
                    min={20}
                    max={4000}
                    value={draft.c_size_gb}
                    onChange={(e) => patchDraft({ c_size_gb: parseInt(e.target.value, 10) || 100 })}
                  />
                </div>
              )}

              {draft.layout_mode === "custom" && (
                <div className="space-y-2 rounded-lg border border-border p-3">
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-medium">Danh sách phân vùng tùy chỉnh (tối đa 4)</span>
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={(draft.custom_partitions?.length || 0) >= 4}
                      onClick={addCustomPartition}
                    >
                      <Plus className="mr-1 size-3.5" />
                      Thêm ổ
                    </Button>
                  </div>
                  {(draft.custom_partitions ?? []).map((part, idx) => (
                    <div key={idx} className="grid grid-cols-1 gap-2 sm:grid-cols-4">
                      <Input
                        placeholder="Nhãn (VD: Windows)"
                        value={part.label}
                        onChange={(e) => updateCustomPartition(idx, { label: e.target.value })}
                      />
                      <Input
                        type="number"
                        min={1}
                        disabled={Boolean(part.fill_remaining)}
                        value={part.size_gb}
                        onChange={(e) =>
                          updateCustomPartition(idx, { size_gb: parseInt(e.target.value, 10) || 50 })
                        }
                      />
                      <label className="flex items-center gap-2 text-xs">
                        <Checkbox
                          checked={Boolean(part.fill_remaining)}
                          onCheckedChange={(v) =>
                            updateCustomPartition(idx, { fill_remaining: Boolean(v) })
                          }
                        />
                        Lấy hết dung lượng còn lại
                      </label>
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() => removeCustomPartition(idx)}
                      >
                        <Trash2 className="size-4" />
                      </Button>
                    </div>
                  ))}
                </div>
              )}

              <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
                <div className="space-y-1.5">
                  <Label htmlFor="pxe-conc">Số máy bung đồng thời (1–20)</Label>
                  <Input
                    id="pxe-conc"
                    type="number"
                    min={1}
                    max={20}
                    value={draft.max_concurrency}
                    onChange={(e) =>
                      patchDraft({ max_concurrency: parseInt(e.target.value, 10) || 5 })
                    }
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="pxe-post-act">Sau khi bung xong</Label>
                  <select
                    id="pxe-post-act"
                    className="flex h-9 w-full rounded-md border border-input bg-background px-3 py-1 text-sm"
                    value={draft.post_action}
                    onChange={(e) => patchDraft({ post_action: e.target.value as PostAction })}
                  >
                    <option value="reboot">Khởi động lại vào Windows</option>
                    <option value="shutdown">Tắt máy</option>
                    <option value="idle">Giữ nguyên màn hình chờ</option>
                  </select>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="pxe-prefix">Tiền tố đặt tên máy (VD: PC-)</Label>
                  <div className="flex gap-2">
                    <Input
                      id="pxe-prefix"
                      value={draft.hostname_prefix}
                      onChange={(e) => patchDraft({ hostname_prefix: e.target.value })}
                    />
                    <Input
                      type="number"
                      min={1}
                      max={999}
                      className="w-20"
                      value={draft.hostname_start_num}
                      onChange={(e) =>
                        patchDraft({ hostname_start_num: parseInt(e.target.value, 10) || 1 })
                      }
                    />
                  </div>
                </div>
              </div>

              {/* SMB & Multicast Quick Controls */}
              <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
                <div className="space-y-3 rounded-lg border border-border p-4">
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-semibold">Truyền ảnh nhanh qua SMB</span>
                    <Button size="sm" variant="outline" onClick={handleAutoShareSMB}>
                      <Share2 className="mr-1.5 size-3.5" />
                      Tự chia sẻ SMB
                    </Button>
                  </div>
                  <Input
                    placeholder="//192.168.1.182/images"
                    value={draft.smb_share_url || ""}
                    onChange={(e) => patchDraft({ smb_share_url: e.target.value })}
                  />
                  <div className="grid grid-cols-2 gap-2">
                    <Input
                      placeholder="SMB Username (tùy chọn)"
                      value={draft.smb_username || ""}
                      onChange={(e) => patchDraft({ smb_username: e.target.value })}
                    />
                    <Input
                      type="password"
                      placeholder={draft.has_smb_password ? "Đã lưu mật khẩu (để trống giữ nguyên)" : "SMB Password"}
                      value={smbPasswordInput}
                      onChange={(e) => setSmbPasswordInput(e.target.value)}
                    />
                  </div>
                  {draft.has_smb_password && (
                    <label className="flex items-center gap-2 text-xs text-muted-foreground">
                      <Checkbox
                        checked={clearSmbPassword}
                        onCheckedChange={(v) => {
                          setDirty(true);
                          setClearSmbPassword(Boolean(v));
                        }}
                      />
                      Xóa mật khẩu SMB đã lưu
                    </label>
                  )}
                </div>

                <div className="space-y-3 rounded-lg border border-border p-4">
                  <div className="flex items-center justify-between">
                    <div>
                      <div className="text-sm font-semibold">Phát sóng Multicast (1 luồng cho cả phòng)</div>
                      <div className="text-xs text-muted-foreground">
                        Phù hợp khi bung đồng loạt 5–50 máy cùng lúc.
                      </div>
                    </div>
                    <Switch
                      checked={draft.multicast_enabled}
                      onCheckedChange={(v) => patchDraft({ multicast_enabled: Boolean(v) })}
                    />
                  </div>
                  <div className="flex items-center justify-between border-t border-border pt-3">
                    <div>
                      <div className="text-sm font-medium">Auto-Approve (tự duyệt máy PXE)</div>
                      <div className="text-xs text-muted-foreground">
                        {isProxy
                          ? "Bị khóa ở chế độ ProxyDHCP để tránh bung nhầm máy ngoài."
                          : "Đang ở Standalone DHCP — có thể bật tự duyệt."}
                      </div>
                    </div>
                    <Switch
                      disabled={isProxy}
                      checked={!isProxy && draft.auto_approve}
                      onCheckedChange={(v) => patchDraft({ auto_approve: Boolean(v) })}
                    />
                  </div>
                </div>
              </div>

              {/* Collapsible Advanced Technical Options (Q4) */}
              <div className="rounded-lg border border-border">
                <button
                  type="button"
                  onClick={() => setShowAdvanced(!showAdvanced)}
                  className="flex w-full items-center justify-between px-4 py-3 text-sm font-medium hover:bg-muted/40"
                >
                  <span>Tùy chọn kỹ thuật nâng cao (Multicast bitrate, UDP port, Scale-down, Auto-Tune)</span>
                  {showAdvanced ? (
                    <ChevronDown className="size-4" />
                  ) : (
                    <ChevronRight className="size-4" />
                  )}
                </button>
                {showAdvanced && (
                  <div className="grid grid-cols-1 gap-4 border-t border-border p-4 sm:grid-cols-2 lg:grid-cols-4">
                    <div className="space-y-1.5">
                      <Label>Số máy tối thiểu Multicast</Label>
                      <Input
                        type="number"
                        min={1}
                        max={100}
                        value={draft.multicast_min_clients}
                        onChange={(e) =>
                          patchDraft({ multicast_min_clients: parseInt(e.target.value, 10) || 2 })
                        }
                      />
                    </div>
                    <div className="space-y-1.5">
                      <Label>Chờ đợt Multicast (giây)</Label>
                      <Input
                        type="number"
                        min={5}
                        max={600}
                        value={draft.multicast_wait_sec}
                        onChange={(e) =>
                          patchDraft({ multicast_wait_sec: parseInt(e.target.value, 10) || 30 })
                        }
                      />
                    </div>
                    <div className="space-y-1.5">
                      <Label>Cổng UDP cơ sở</Label>
                      <Input
                        type="number"
                        step={2}
                        value={draft.multicast_port_base}
                        onChange={(e) =>
                          patchDraft({ multicast_port_base: parseInt(e.target.value, 10) || 9000 })
                        }
                      />
                    </div>
                    <div className="space-y-1.5">
                      <Label>Giới hạn tốc độ (VD: 800m)</Label>
                      <Input
                        value={draft.multicast_max_bitrate || ""}
                        onChange={(e) => patchDraft({ multicast_max_bitrate: e.target.value })}
                      />
                    </div>
                    <label className="flex items-center gap-2 text-xs sm:col-span-2">
                      <Checkbox
                        checked={draft.allow_scale_down}
                        onCheckedChange={(v) => patchDraft({ allow_scale_down: Boolean(v) })}
                      />
                      Cho phép tự co giãn dung lượng ổ C: khi ổ đĩa máy trạm nhỏ hơn cấu hình
                    </label>
                    <label className="flex items-center gap-2 text-xs sm:col-span-2">
                      <Checkbox
                        checked={draft.network_auto_tune}
                        onCheckedChange={(v) => patchDraft({ network_auto_tune: Boolean(v) })}
                      />
                      Bật Network Auto-Tune (tự điều tiết tốc độ Multicast/Unicast theo nghẽn mạng)
                    </label>
                  </div>
                )}
              </div>

              <div className="flex justify-end">
                <Button onClick={handleSaveConfig} disabled={saving}>
                  <Save className="mr-1.5 size-4" />
                  {saving ? "Đang lưu..." : "Lưu cấu hình bung ảnh"}
                </Button>
              </div>
            </CardContent>
          </Card>
        </TabsContent>

        {/* Sub-tab 3: Post-Install Template (runs automatically after PXE imaging) */}
        <TabsContent value="postinstall" className="space-y-4">
          <Card>
            <CardHeader>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <CardTitle className="text-base">
                    Tác vụ tự chạy sau khi bung Windows (Post-Install)
                  </CardTitle>
                  <CardDescription>
                    Các mục chọn ở đây sẽ tự động chạy trong lần khởi động đầu tiên sau khi bung ảnh PXE (và có thể nạp lại bên tab Phòng máy Windows).
                  </CardDescription>
                </div>
                <div className="flex items-center gap-2">
                  <Label htmlFor="pi-enable-switch" className="text-sm">
                    Bật Post-Install
                  </Label>
                  <Switch
                    id="pi-enable-switch"
                    checked={Boolean(draft.post_install.enabled)}
                    onCheckedChange={(v) => patchPostInstall({ enabled: Boolean(v) })}
                  />
                </div>
              </div>
            </CardHeader>
            <CardContent className="space-y-5">
              <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
                <label className="flex items-center justify-between rounded-lg border border-border p-3 text-sm">
                  <span>Tự cài LAN Deploy WinAgent</span>
                  <Switch
                    checked={Boolean(draft.post_install.install_win_agent)}
                    onCheckedChange={(v) => patchPostInstall({ install_win_agent: Boolean(v) })}
                  />
                </label>
                <label className="flex items-center justify-between rounded-lg border border-border p-3 text-sm">
                  <span>Tự cài Driver thiếu Online</span>
                  <Switch
                    checked={Boolean(draft.post_install.online_drivers)}
                    onCheckedChange={(v) => patchPostInstall({ online_drivers: Boolean(v) })}
                  />
                </label>
                <label className="flex items-center justify-between rounded-lg border border-border p-3 text-sm">
                  <span>Khởi động lại sau khi xong</span>
                  <Switch
                    checked={Boolean(draft.post_install.reboot_after)}
                    onCheckedChange={(v) => patchPostInstall({ reboot_after: Boolean(v) })}
                  />
                </label>
              </div>

              {/* Office 365 LAN ODT */}
              <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border p-3">
                <div>
                  <div className="text-sm font-medium">Cài Microsoft Office 365 / Suite qua LAN (ODT)</div>
                  <div className="text-xs text-muted-foreground">
                    {snapshot.office365?.payload_ready
                      ? `Bộ cài sẵn sàng (${formatBytes(snapshot.office365.payload_size_bytes)})`
                      : snapshot.office365?.downloading
                        ? `Đang tải: ${snapshot.office365.progress || "..."}`
                        : "Chưa tải bộ cài Office về Server"}
                  </div>
                </div>
                <div className="flex items-center gap-3">
                  <Button size="sm" variant="outline" onClick={handleDownloadOffice365}>
                    <Download className="mr-1.5 size-3.5" />
                    Tải bộ cài Office
                  </Button>
                  <Switch
                    checked={Boolean(draft.post_install.office365?.enabled)}
                    onCheckedChange={(v) =>
                      patchPostInstall({
                        office365: {
                          ...(draft.post_install.office365 || { enabled: false }),
                          enabled: Boolean(v),
                        },
                      })
                    }
                  />
                </div>
              </div>

              {/* Winget Apps */}
              <div className="space-y-2">
                <Label>Ứng dụng cài tự động (Winget-Lite)</Label>
                <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
                  {(catalog?.winget_presets ?? []).map((p) => (
                    <label
                      key={p.id}
                      className="flex cursor-pointer items-center gap-2 rounded-md border border-border px-3 py-2 text-xs hover:bg-muted/40"
                    >
                      <Checkbox
                        checked={(draft.post_install.winget_packages ?? []).includes(p.id)}
                        onCheckedChange={() => toggleStringInPI("winget_packages", p.id)}
                      />
                      <span className="truncate font-medium">{p.name}</span>
                    </label>
                  ))}
                </div>
                <Input
                  placeholder="Thêm Winget Package ID khác (VD: VideoLAN.VLC, 7zip.7zip)"
                  value={wingetCustomText}
                  onChange={(e) => {
                    setDirty(true);
                    setWingetCustomText(e.target.value);
                  }}
                />
              </div>

              {/* 30 Windows Utilities */}
              <div className="space-y-2">
                <Label>30 Tiện ích tối ưu Windows</Label>
                <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                  {groupedUtilities.map((grp) => (
                    <div key={grp.key} className="space-y-2 rounded-lg border border-border p-3">
                      <div className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                        {grp.label}
                      </div>
                      <div className="space-y-1.5">
                        {grp.items.map((t) => (
                          <label key={t.id} className="flex cursor-pointer items-start gap-2 text-xs">
                            <Checkbox
                              checked={(draft.post_install.builtin_tasks ?? []).includes(t.id)}
                              onCheckedChange={() => toggleStringInPI("builtin_tasks", t.id)}
                              className="mt-0.5"
                            />
                            <span>{t.name}</span>
                          </label>
                        ))}
                      </div>
                    </div>
                  ))}
                </div>
              </div>

              <div className="flex justify-end">
                <Button onClick={handleSaveConfig} disabled={saving}>
                  <Save className="mr-1.5 size-4" />
                  {saving ? "Đang lưu..." : "Lưu cấu hình Post-Install"}
                </Button>
              </div>
            </CardContent>
          </Card>
        </TabsContent>

        {/* Sub-tab 4: Images & Engines */}
        <TabsContent value="images" className="space-y-4">
          <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle className="flex items-center gap-2 text-base">
                  <HardDrive className="size-4" />
                  Kho ảnh hệ điều hành (images/)
                </CardTitle>
                <CardDescription>
                  Chép file <code>.wim</code>, <code>.esd</code>, <code>.img.zst</code> hoặc <code>.tbi</code> vào thư mục <code>images/</code> trên Server.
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
                      <Badge variant={draft.image_name === img.name ? "default" : "outline"}>
                        {draft.image_name === img.name ? "Đang chọn" : img.engine}
                      </Badge>
                    </div>
                  ))
                )}
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle className="text-base">Engine bung ảnh (Built-in &amp; Plugin)</CardTitle>
                <CardDescription>
                  Trạng thái các engine sẵn có trên máy chủ PXE.
                </CardDescription>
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
        </TabsContent>
      </Tabs>

      {/* Hardware Detail Dialog */}
      <Dialog open={Boolean(hwClient)} onOpenChange={(o) => !o && setHwClient(null)}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>
              Thông số phần cứng — {hwClient?.display_name || hwClient?.id}
            </DialogTitle>
            <DialogDescription>
              {hwClient?.registration.system_model || hwClient?.registration.board_product || "Máy trạm PXE"}
            </DialogDescription>
          </DialogHeader>
          {hwClient && (
            <div className="space-y-3 text-sm">
              <div className="grid grid-cols-2 gap-2 rounded-lg border border-border p-3 text-xs">
                <div><strong>IP:</strong> {hwClient.registration.ip}</div>
                <div><strong>MAC:</strong> {hwClient.registration.mac}</div>
                <div><strong>CPU:</strong> {hwClient.registration.cpu_model || "--"}</div>
                <div><strong>RAM:</strong> {formatRAM(hwClient.registration.ram_bytes)}</div>
                <div><strong>Firmware:</strong> {hwClient.registration.firmware}</div>
                <div><strong>NIC Link:</strong> {hwClient.registration.nic_link_mbps || "--"} Mbps</div>
              </div>
              <div className="space-y-1.5">
                <div className="text-xs font-semibold uppercase text-muted-foreground">Ổ đĩa phát hiện</div>
                {(hwClient.registration.disks ?? []).map((d) => (
                  <div key={d.path} className="rounded-md border border-border p-2 font-mono text-xs">
                    {d.path} · {formatBytes(d.size_bytes)} · {d.model || d.transport} ({d.part_table})
                  </div>
                ))}
              </div>
            </div>
          )}
        </DialogContent>
      </Dialog>

      {/* Client Log Dialog */}
      <Dialog open={logModalOpen} onOpenChange={setLogModalOpen}>
        <DialogContent className="max-w-3xl">
          <DialogHeader>
            <DialogTitle>{logModalTitle}</DialogTitle>
            <DialogDescription>Nhật ký bung ảnh / Post-Install chi tiết.</DialogDescription>
          </DialogHeader>
          <pre className="max-h-[60vh] overflow-auto rounded-md border border-border bg-black/90 p-3 font-mono text-xs text-zinc-200 whitespace-pre-wrap">
            {logModalText}
          </pre>
        </DialogContent>
      </Dialog>
    </div>
  );
}

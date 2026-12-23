import { useCallback, useRef, useState } from "react";
import { toast } from "@/index";
import {
  clientLabel,
  countPendingDeployClients,
  resolveClientDisk,
} from "@/lib/pxe-utils";
import {
  runServerAction,
  serverClient,
  type PXEClientAction,
} from "@/lib/server-client";
import type {
  ClientLayoutOverride,
  ClientStatus,
  DeployConfig,
  ServerSnapshot,
  StartCaptureRequest,
} from "@/types/api";

interface UsePXEActionsParams {
  snapshot: ServerSnapshot;
  draft: DeployConfig;
  dirty: boolean;
  isProxy: boolean;
  smbPasswordInput: string;
  clearSmbPassword: boolean;
  wingetCustomText: string;
  selectedDisks: Record<string, string>;
  setDirty: (dirty: boolean) => void;
  patchDraft: (patch: Partial<DeployConfig>) => void;
  clearPendingInputs: () => void;
  onRefreshSnapshot: () => void;
}

const CLIENT_ACTION_LABELS: Record<PXEClientAction, string> = {
  reboot: "khởi động lại",
  shutdown: "tắt máy",
  cancel: "cancel",
  reject: "reject",
  "multicast-kick": "multicast-kick",
};

export function usePXEActions({
  snapshot,
  draft,
  dirty,
  isProxy,
  smbPasswordInput,
  clearSmbPassword,
  wingetCustomText,
  selectedDisks,
  setDirty,
  patchDraft,
  clearPendingInputs,
  onRefreshSnapshot,
}: UsePXEActionsParams) {
  const [saving, setSaving] = useState(false);
  const [probingMulticast, setProbingMulticast] = useState(false);
  const [togglingMulticast, setTogglingMulticast] = useState(false);
  const [logModalOpen, setLogModalOpen] = useState(false);
  const [logModalTitle, setLogModalTitle] = useState("");
  const [logModalText, setLogModalText] = useState("");

  const latestRef = useRef({ selectedDisks, onRefreshSnapshot });
  latestRef.current = { selectedDisks, onRefreshSnapshot };

  async function handleSaveConfig() {
    setSaving(true);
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

    await runServerAction(() => serverClient.saveConfig(payload), {
      successMessage: "Đã lưu cấu hình triển khai vào config.json",
      errorMessage: "Lỗi lưu cấu hình",
      onSuccess: () => {
        setDirty(false);
        clearPendingInputs();
        onRefreshSnapshot();
      },
      onFinally: () => setSaving(false),
    });
  }

  async function handleSetClientLayout(
    c: ClientStatus,
    override: ClientLayoutOverride | null
  ) {
    const name = clientLabel(c);
    await runServerAction(() => serverClient.setClientLayout(c.id, override), {
      successMessage: override
        ? `Đã lưu chia ổ riêng cho ${name}`
        : `Đã đưa ${name} về cấu hình chia ổ chung`,
      errorMessage: "Lưu chia ổ riêng thất bại",
      rethrow: true,
      onSuccess: onRefreshSnapshot,
    });
  }

  const handleApproveClient = useCallback(
    (
      c: ClientStatus,
      opts?: { force_unicast?: boolean; allow_removable_disk?: boolean }
    ) => {
      const disk = resolveClientDisk(c, latestRef.current.selectedDisks);
      const name = clientLabel(c);
      void runServerAction(() => serverClient.approveClient(c.id, disk, opts), {
        successMessage: opts?.force_unicast
          ? `Đã duyệt tách Unicast cho ${name}`
          : `Đã duyệt bung ảnh cho ${name}`,
        errorMessage: "Không thể duyệt máy",
        onSuccess: latestRef.current.onRefreshSnapshot,
      });
    },
    []
  );

  function handleProbeAllNetwork() {
    void runServerAction(() => serverClient.probeAllNetwork(), {
      successMessage: (res) =>
        `Đã gửi lệnh đo tốc độ mạng tới ${res?.queued ?? 0} máy trạm`,
      errorMessage: "Lỗi đo mạng toàn phòng",
      onSuccess: onRefreshSnapshot,
    });
  }

  async function handleToggleMulticast(enabled: boolean) {
    setTogglingMulticast(true);
    const payload: DeployConfig = {
      ...snapshot.config,
      auto_approve: isProxy ? false : snapshot.config.auto_approve,
      multicast_enabled: enabled,
      smb_password: "",
      clear_smb_password: false,
    };
    await runServerAction(() => serverClient.saveConfig(payload), {
      successMessage: enabled
        ? "Đã bật chế độ phát sóng Multicast"
        : "Đã chuyển sang chế độ Unicast",
      errorMessage: "Không thể chuyển chế độ phát sóng",
      onSuccess: () => {
        if (dirty) {
          patchDraft({ multicast_enabled: enabled });
        }
        onRefreshSnapshot();
      },
      onFinally: () => setTogglingMulticast(false),
    });
  }

  function handleStartCapture(c: ClientStatus, req: StartCaptureRequest) {
    void runServerAction(() => serverClient.startClientCapture(c.id, req), {
      successMessage: `Đã gửi lệnh Capture ${req.output_name} cho ${clientLabel(c)}`,
      errorMessage: "Không thể bắt đầu Capture",
      onSuccess: onRefreshSnapshot,
    });
  }

  function handleAutoShareCapturesSMB() {
    void runServerAction(() => serverClient.autoShareCapturesSMB(), {
      successMessage: (res) =>
        res.share_url
          ? `Đã tạo share ghi captures/: ${res.share_url}`
          : "Đã tạo SMB share captures/ có quyền ghi",
      errorMessage: "Lỗi tạo SMB share captures/",
      onSuccess: onRefreshSnapshot,
    });
  }

  function handleApproveAll() {
    const pendingCount = countPendingDeployClients(snapshot.clients ?? []);
    if (pendingCount === 0) {
      toast.info("Không có máy PXE nào đang chờ duyệt");
      return;
    }
    if (
      !window.confirm(
        `Duyệt bung ảnh hàng loạt cho ${pendingCount} máy đang chờ? Dữ liệu trên ổ đĩa đích sẽ bị ghi đè.`
      )
    ) {
      return;
    }
    void runServerAction(() => serverClient.approveAllClients(), {
      successMessage: (res) => `Đã duyệt ${res?.approved ?? pendingCount} máy chờ`,
      errorMessage: "Lỗi duyệt tất cả",
      onSuccess: onRefreshSnapshot,
    });
  }

  const handleClientAction = useCallback((c: ClientStatus, action: PXEClientAction) => {
    const label = CLIENT_ACTION_LABELS[action];
    void runServerAction(() => serverClient.clientAction(c.id, action), {
      successMessage: `Đã gửi lệnh "${label}" tới ${clientLabel(c)}`,
      errorMessage: `Lỗi ${label}`,
      onSuccess: latestRef.current.onRefreshSnapshot,
    });
  }, []);

  const openClientLogs = useCallback(async (c: ClientStatus) => {
    setLogModalTitle(`Nhật ký bung ảnh — ${clientLabel(c)}`);
    setLogModalText("Đang tải nhật ký...");
    setLogModalOpen(true);
    try {
      setLogModalText(await serverClient.fetchClientLogs(c.id));
    } catch (err) {
      setLogModalText(`Lỗi tải log: ${err instanceof Error ? err.message : String(err)}`);
    }
  }, []);

  function handleAutoShareSMB() {
    void runServerAction(() => serverClient.autoShareSMB(), {
      successMessage: (res) =>
        res.share_url
          ? `Đã tự chia sẻ SMB: ${res.share_url}`
          : "Đã tự động chia sẻ SMB thư mục images/",
      errorMessage: "Lỗi tự chia sẻ SMB",
      onSuccess: (res) => {
        if (res.share_url) {
          patchDraft({
            smb_share_url: res.share_url,
            ...(res.username ? { smb_username: res.username } : {}),
          });
        }
        onRefreshSnapshot();
      },
    });
  }

  function handleDownloadOffice365() {
    void runServerAction(() => serverClient.downloadOffice365(), {
      successMessage: (res) =>
        res?.download_stage || "Đã bắt đầu tải bộ cài Office 365 (ODT) về Server...",
      errorMessage: "Lỗi tải Office 365",
      onSuccess: onRefreshSnapshot,
    });
  }

  async function handleMulticastAction(
    endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe",
    label: string
  ) {
    if (endpoint === "/api/multicast/probe") {
      setProbingMulticast(true);
      try {
        const report = await serverClient.probeMulticast();
        onRefreshSnapshot();
        const detail = report.summary || report.socket_error || label;
        switch (report.status) {
          case "good":
            toast.success(detail);
            break;
          case "degraded":
            toast.warning(detail);
            break;
          case "unsupported":
            toast.error(detail);
            break;
          default:
            toast.info(detail);
            break;
        }
      } catch (err) {
        toast.error(err instanceof Error ? err.message : "Lỗi đo Multicast");
      } finally {
        setProbingMulticast(false);
      }
      return;
    }

    void runServerAction(() => serverClient.multicastAction(endpoint), {
      successMessage: (res) => {
        if (endpoint === "/api/multicast/start" && typeof res?.clients === "number") {
          return `Đã phát sóng Multicast tới ${res.clients} máy`;
        }
        if (endpoint === "/api/multicast/cancel" && res?.cancelled === false) {
          return "Không có đợt Multicast nào đang chạy";
        }
        return label;
      },
      errorMessage: "Lỗi điều khiển Multicast",
      onSuccess: onRefreshSnapshot,
    });
  }

  return {
    saving,
    probingMulticast,
    togglingMulticast,
    logModalOpen,
    logModalTitle,
    logModalText,
    setLogModalOpen,
    handleSaveConfig,
    handleSetClientLayout,
    handleApproveClient,
    handleProbeAllNetwork,
    handleToggleMulticast,
    handleStartCapture,
    handleAutoShareCapturesSMB,
    handleApproveAll,
    handleClientAction,
    openClientLogs,
    handleAutoShareSMB,
    handleDownloadOffice365,
    handleMulticastAction,
  };
}

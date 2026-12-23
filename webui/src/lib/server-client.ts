import { toast } from "@/index";
import { apiRequest } from "@/lib/api";
import type {
  AutoShareSMBResponse,
  ClientLayoutOverride,
  ClientLogResponse,
  DeployConfig,
  LANScanReport,
  MulticastProbeReport,
  Office365Status,
  RuntimeNetworkStatus,
  RuntimeNetworkUpdateRequest,
  ServerUpdateStatus,
  StartCaptureRequest,
  TeraByteDownloadResponse,
  UploadsListResponse,
  WinAgentAction,
  WinAgentCollectPayload,
  WinAgentCustomSelection,
  WinAgentDispatchRequest,
  WinAgentDispatchResponse,
  WinAgentScriptPayload,
} from "@/types/api";

export type PXEClientAction = "cancel" | "reject" | "multicast-kick" | "reboot" | "shutdown";
export type { WinAgentAction };

export const serverClient = {
  saveConfig(payload: DeployConfig & { admin_pin?: string }) {
    return apiRequest("/api/config", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  },
  approveClient(
    id: string,
    targetDisk: string,
    opts?: { force_unicast?: boolean; allow_removable_disk?: boolean }
  ) {
    return apiRequest(`/api/clients/${encodeURIComponent(id)}/approve`, {
      method: "POST",
      body: JSON.stringify({
        target_disk: targetDisk,
        ...(opts?.force_unicast ? { force_unicast: true } : {}),
        ...(opts?.allow_removable_disk ? { allow_removable_disk: true } : {}),
      }),
    });
  },
  setClientLayout(id: string, layoutOverride: ClientLayoutOverride | null) {
    return apiRequest(`/api/clients/${encodeURIComponent(id)}/layout`, {
      method: "POST",
      body: JSON.stringify({ layout_override: layoutOverride }),
    });
  },
  startClientCapture(id: string, req: StartCaptureRequest) {
    return apiRequest(`/api/clients/${encodeURIComponent(id)}/capture`, {
      method: "POST",
      body: JSON.stringify(req),
    });
  },
  approveAllClients() {
    return apiRequest<{ approved?: number; skipped?: number }>("/api/clients/approve-all", {
      method: "POST",
    });
  },
  clientAction(id: string, action: PXEClientAction) {
    return apiRequest(`/api/clients/${encodeURIComponent(id)}/${action}`, {
      method: "POST",
    });
  },
  async fetchClientLogs(id: string): Promise<string> {
    const res = await apiRequest<ClientLogResponse | string>(
      `/api/clients/${encodeURIComponent(id)}/logs`
    );
    if (typeof res === "string") return res;
    if (res && typeof res === "object" && typeof res.log === "string") {
      const header = res.truncated
        ? `[Lưu ý: Nhật ký bị cắt bớt do vượt giới hạn dung lượng (${res.size_bytes} bytes)]\n\n`
        : "";
      return `${header}${res.log}`;
    }
    return JSON.stringify(res, null, 2);
  },
  autoShareSMB() {
    return apiRequest<AutoShareSMBResponse>("/api/smb/auto-share", {
      method: "POST",
    });
  },
  autoShareCapturesSMB() {
    return apiRequest<AutoShareSMBResponse>("/api/smb/auto-share-captures", {
      method: "POST",
    });
  },
  downloadOffice365() {
    return apiRequest<Office365Status>("/api/office365/download", { method: "POST" });
  },
  multicastAction(endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe") {
    return apiRequest<Record<string, unknown>>(endpoint, { method: "POST" });
  },
  probeMulticast() {
    return apiRequest<MulticastProbeReport>("/api/multicast/probe", { method: "POST" });
  },
  probeAllNetwork() {
    return apiRequest<{ queued: number }>("/api/network/probe", { method: "POST" });
  },
  dispatchWinAgents(
    agentIDs: string[],
    action: WinAgentAction,
    custom?: WinAgentCustomSelection,
    script?: WinAgentScriptPayload,
    collect?: WinAgentCollectPayload
  ) {
    const body: WinAgentDispatchRequest = { agent_ids: agentIDs, action };
    if (custom) body.custom = custom;
    if (script) body.script = script;
    if (collect) body.collect = collect;
    return apiRequest<WinAgentDispatchResponse>("/api/win-agents/dispatch", {
      method: "POST",
      body: JSON.stringify(body),
    });
  },
  listUploads() {
    return apiRequest<UploadsListResponse>("/api/uploads");
  },
  deleteUpload(id: string) {
    return apiRequest<{ ok: boolean }>(`/api/uploads/${encodeURIComponent(id)}`, {
      method: "DELETE",
    });
  },
  clearUploads() {
    return apiRequest<{ removed: number }>("/api/uploads", {
      method: "DELETE",
    });
  },
  async fetchWinAgentLogs(id: string): Promise<string> {
    const res = await apiRequest<string>(`/api/win-agents/${encodeURIComponent(id)}/logs`);
    return typeof res === "string" ? res : JSON.stringify(res, null, 2);
  },
  triggerLANScan() {
    return apiRequest<LANScanReport>("/api/lan/scan", { method: "POST" });
  },
  applyRuntimeNetwork(payload: RuntimeNetworkUpdateRequest) {
    return apiRequest<RuntimeNetworkStatus>("/api/runtime/network", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  },
  checkServerUpdate() {
    return apiRequest<ServerUpdateStatus>("/api/server/update/check", { method: "POST" });
  },
  applyServerUpdate() {
    return apiRequest<ServerUpdateStatus>("/api/server/update/apply", { method: "POST" });
  },
  selectTbiPartition(clientId: string, partId: string) {
    return apiRequest(`/api/clients/${encodeURIComponent(clientId)}/select-tbi-partition`, {
      method: "POST",
      body: JSON.stringify({ part_id: partId }),
    });
  },
  downloadTerabytePlugin() {
    return apiRequest<TeraByteDownloadResponse>("/api/plugins/terabyte/download", {
      method: "POST",
    });
  },
  importTerabytePlugin(formData: FormData) {
    return apiRequest<TeraByteDownloadResponse>("/api/plugins/terabyte/import", {
      method: "POST",
      body: formData,
    });
  },
  clearConsoleLogs() {
    return apiRequest("/api/console/clear", { method: "POST" });
  },
};

export async function runServerAction<T>(
  action: () => Promise<T>,
  opts: {
    successMessage?: string | ((result: T) => string);
    warningMessage?: (result: T) => string | undefined;
    errorMessage: string;
    rethrow?: boolean;
    onSuccess?: (result: T) => void;
    onFinally?: () => void;
  }
): Promise<T | undefined> {
  try {
    const res = await action();
    const warning = opts.warningMessage?.(res);
    if (warning) {
      toast.warning(warning);
    } else if (opts.successMessage) {
      let msg: string;
      if (typeof opts.successMessage === "function") {
        msg = opts.successMessage(res);
      } else if (
        res &&
        typeof res === "object" &&
        "message" in res &&
        typeof (res as { message?: unknown }).message === "string" &&
        (res as { message: string }).message.trim()
      ) {
        msg = (res as { message: string }).message.trim();
      } else {
        msg = opts.successMessage;
      }
      if (msg) {
        toast.success(msg);
      }
    }
    opts.onSuccess?.(res);
    return res;
  } catch (err) {
    toast.error(err instanceof Error ? err.message : opts.errorMessage);
    if (opts.rethrow) {
      throw err;
    }
    return undefined;
  } finally {
    opts.onFinally?.();
  }
}

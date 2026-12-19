import { toast } from "@/index";
import { apiRequest } from "@/lib/api";
import type {
  DeployConfig,
  DHCPMode,
  ServerUpdateStatus,
  WinAgentCustomSelection,
} from "@/types/api";

export interface RuntimeNetworkPayload {
  mode: DHCPMode;
  interface: string;
  ip: string;
  pool_start: string;
  pool_end: string;
  mask: string;
  pxe_enabled: boolean;
  persist: boolean;
}

export type PXEClientAction = "cancel" | "reject" | "multicast-kick";
export type WinAgentAction = "run_tasks" | "uwf_freeze" | "uwf_unfreeze" | "uninstall";

export const serverClient = {
  saveConfig(payload: DeployConfig & { admin_pin?: string }) {
    return apiRequest("/api/config", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  },
  approveClient(id: string, targetDisk: string) {
    return apiRequest(`/api/clients/${encodeURIComponent(id)}/approve`, {
      method: "POST",
      body: JSON.stringify({ target_disk: targetDisk }),
    });
  },
  approveAllClients() {
    return apiRequest("/api/clients/approve-all", { method: "POST" });
  },
  clientAction(id: string, action: PXEClientAction) {
    return apiRequest(`/api/clients/${encodeURIComponent(id)}/${action}`, {
      method: "POST",
    });
  },
  async fetchClientLogs(id: string): Promise<string> {
    const res = await apiRequest<string>(`/api/clients/${encodeURIComponent(id)}/logs`);
    return typeof res === "string" ? res : JSON.stringify(res, null, 2);
  },
  autoShareSMB() {
    return apiRequest<{ smb_url?: string; message?: string }>("/api/smb/auto-share", {
      method: "POST",
    });
  },
  downloadOffice365() {
    return apiRequest("/api/office365/download", { method: "POST" });
  },
  multicastAction(endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe") {
    return apiRequest(endpoint, { method: "POST" });
  },
  dispatchWinAgents(
    agentIDs: string[],
    action: WinAgentAction,
    selection?: WinAgentCustomSelection
  ) {
    const body: Record<string, unknown> = { agent_ids: agentIDs, action };
    if (selection) body.selection = selection;
    return apiRequest("/api/win-agents/dispatch", {
      method: "POST",
      body: JSON.stringify(body),
    });
  },
  async fetchWinAgentLogs(id: string): Promise<string> {
    const res = await apiRequest<string>(`/api/win-agents/${encodeURIComponent(id)}/logs`);
    return typeof res === "string" ? res : JSON.stringify(res, null, 2);
  },
  triggerLANScan() {
    return apiRequest("/api/lan/scan", { method: "POST" });
  },
  applyRuntimeNetwork(payload: RuntimeNetworkPayload) {
    return apiRequest("/api/runtime/network", {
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
};

export async function runServerAction<T>(
  action: () => Promise<T>,
  opts: {
    successMessage?: string | ((result: T) => string);
    errorMessage: string;
    onSuccess?: (result: T) => void;
    onFinally?: () => void;
  }
): Promise<T | undefined> {
  try {
    const res = await action();
    if (opts.successMessage) {
      const msg =
        typeof opts.successMessage === "function"
          ? opts.successMessage(res)
          : opts.successMessage;
      toast.success(msg);
    }
    opts.onSuccess?.(res);
    return res;
  } catch (err) {
    toast.error(err instanceof Error ? err.message : opts.errorMessage);
    return undefined;
  } finally {
    opts.onFinally?.();
  }
}

import { useCallback, useEffect, useRef, useState } from "react";
import {
  HardDrive,
  LayoutDashboard,
  LogOut,
  MonitorCheck,
  Moon,
  Settings,
  Sun,
} from "lucide-react";
import {
  Badge,
  Button,
  Separator,
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarTrigger,
  Toaster,
  toast,
  useSidebar,
} from "@/index";
import { ClientPortal } from "@/components/client-portal";
import { PxeStatusBadge } from "@/components/pxe-status-badge";
import { apiRequest, formatDhcpMode, getOnlineWinCount } from "@/lib/api";
import { runServerAction, serverClient } from "@/lib/server-client";
import { useAppRoute } from "@/lib/router";
import type { AuthStatus, ClientDelta, ConsoleLogEntry, ServerSnapshot } from "@/types/api";
import { OverviewView, type NavSection } from "@/views/overview-view";
import { PXEWorkflowView } from "@/views/pxe-workflow-view";
import { SystemView } from "@/views/system-view";
import { WindowsLabView } from "@/views/windows-lab-view";

const NAV_ITEMS: Array<{
  id: NavSection;
  label: string;
  icon: typeof LayoutDashboard;
}> = [
  { id: "overview", label: "Tổng quan", icon: LayoutDashboard },
  { id: "pxe", label: "Bung ảnh PXE", icon: HardDrive },
  { id: "windows", label: "Phòng máy Windows", icon: MonitorCheck },
  { id: "system", label: "Hệ thống", icon: Settings },
];

function AppSidebar({
  section,
  snapshot,
  pendingPXE,
  onlineWin,
  onNavigate,
}: {
  section: NavSection;
  snapshot: ServerSnapshot | null;
  pendingPXE: number;
  onlineWin: number;
  onNavigate: (nextSection: NavSection, nextSubtab?: string) => void;
}) {
  const { setOpenMobile } = useSidebar();

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <div className="flex h-10 items-center gap-2.5 px-1.5 group-data-[collapsible=icon]/sidebar:justify-center group-data-[collapsible=icon]/sidebar:px-0">
          <div className="flex size-8 shrink-0 items-center justify-center rounded-md bg-sidebar-primary text-sidebar-primary-foreground">
            <HardDrive className="size-4" />
          </div>
          <div className="min-w-0 leading-tight group-data-[collapsible=icon]/sidebar:hidden">
            <div className="truncate text-sm font-semibold tracking-tight">LAN Deploy</div>
            <div className="truncate text-[11px] text-sidebar-foreground/60">
              Quản trị phòng máy
            </div>
          </div>
        </div>
      </SidebarHeader>

      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupLabel>Điều hướng</SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              {NAV_ITEMS.map((item) => {
                const Icon = item.icon;
                const isActive = section === item.id;
                const badgeCount =
                  item.id === "pxe" ? pendingPXE : item.id === "windows" ? onlineWin : 0;

                return (
                  <SidebarMenuItem key={item.id}>
                    <SidebarMenuButton
                      isActive={isActive}
                      tooltip={item.label}
                      onClick={() => {
                        onNavigate(item.id);
                        setOpenMobile(false);
                      }}
                    >
                      <Icon />
                      <span className="truncate group-data-[collapsible=icon]/sidebar:hidden">
                        {item.label}
                      </span>
                      {badgeCount > 0 && <SidebarMenuBadge>{badgeCount}</SidebarMenuBadge>}
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                );
              })}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>

      <SidebarFooter>
        <div className="flex items-center justify-between gap-2 px-1.5 py-1 text-xs text-sidebar-foreground/70 group-data-[collapsible=icon]/sidebar:justify-center group-data-[collapsible=icon]/sidebar:px-0">
          <span className="truncate font-mono group-data-[collapsible=icon]/sidebar:hidden">
            {snapshot?.server_ip || "--"}
          </span>
          <PxeStatusBadge
            pxeState={snapshot?.runtime_network?.pxe_state}
            pxeActive={snapshot?.pxe_active}
            mode="sidebar"
            title={
              snapshot?.runtime_network?.pxe_error ||
              snapshot?.runtime_network?.standby_reason ||
              (snapshot?.pxe_active ? "PXE đang hoạt động" : "PXE đang dừng")
            }
          />
        </div>
      </SidebarFooter>
    </Sidebar>
  );
}

export function App() {
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [authError, setAuthError] = useState<string | null>(null);
  const [snapshot, setSnapshot] = useState<ServerSnapshot | null>(null);
  const [consoleLogs, setConsoleLogs] = useState<ConsoleLogEntry[]>([]);
  const maxConsoleEntriesRef = useRef(500);
  const snapshotRevRef = useRef<number | null>(null);
  const { section, subtab, navigate: handleNavigate } = useAppRoute();
  const [dark, setDark] = useState(() => {
    if (typeof window === "undefined") return true;
    try {
      const saved = window.localStorage.getItem("lan-deploy:theme");
      return saved === null ? true : saved === "dark";
    } catch {
      return true;
    }
  });

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    try {
      window.localStorage.setItem("lan-deploy:theme", dark ? "dark" : "light");
    } catch {
      // ignore storage quota/privacy mode errors
    }
  }, [dark]);

  const loadSnapshot = useCallback(async () => {
    try {
      const data = await apiRequest<ServerSnapshot>("/api/snapshot");
      if (typeof data.rev === "number") {
        snapshotRevRef.current = data.rev;
      }
      setSnapshot(data);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Không thể tải dữ liệu máy chủ");
    }
  }, []);

  const loadConsoleLogs = useCallback(async () => {
    try {
      const data = await apiRequest<{ entries?: ConsoleLogEntry[]; max_entries?: number }>(
        "/api/console/logs"
      );
      if (typeof data?.max_entries === "number" && data.max_entries > 0) {
        maxConsoleEntriesRef.current = data.max_entries;
      }
      if (Array.isArray(data?.entries)) {
        setConsoleLogs(data.entries);
      }
    } catch {
      // Ignore transient console fetch errors
    }
  }, []);

  const clearConsoleLogs = useCallback(async () => {
    await runServerAction(() => serverClient.clearConsoleLogs(), {
      successMessage: "Đã xóa màn hình Console Server",
      errorMessage: "Lỗi xóa Console",
      onSuccess: () => setConsoleLogs([]),
    });
  }, []);

  const checkAuthStatus = useCallback(async () => {
    setAuthError(null);
    try {
      const r = await fetch("/api/auth/status", { cache: "no-store" });
      if (!r.ok) {
        throw new Error(`HTTP ${r.status}`);
      }
      const st = (await r.json()) as AuthStatus;
      setAuth(st);
    } catch (err) {
      setAuthError(
        err instanceof Error ? err.message : "Không thể kết nối máy chủ LAN Deploy"
      );
    }
  }, []);

  // Check Admin Auth on initial load (fail-closed on network/server error)
  useEffect(() => {
    void checkAuthStatus();
  }, [checkAuthStatus]);

  // Start Snapshot + SSE only when authenticated
  useEffect(() => {
    if (!auth?.authenticated) return;
    loadSnapshot();
    loadConsoleLogs();

    const applyFullSnapshot = (raw: string) => {
      try {
        const parsed = JSON.parse(raw);
        if (parsed && typeof parsed === "object" && "dhcp_mode" in parsed && "config" in parsed) {
          const snap = parsed as ServerSnapshot;
          if (typeof snap.rev === "number") {
            snapshotRevRef.current = snap.rev;
          }
          setSnapshot(snap);
        }
      } catch {
        // ignore non-JSON keepalive
      }
    };

    const es = new EventSource("/api/events");
    es.onmessage = (ev) => applyFullSnapshot(ev.data);
    es.addEventListener("snapshot", (ev) => {
      applyFullSnapshot((ev as MessageEvent).data);
    });
    es.addEventListener("client_delta", (ev) => {
      try {
        const delta = JSON.parse((ev as MessageEvent).data) as ClientDelta;
        if (!delta || typeof delta.base_rev !== "number" || typeof delta.rev !== "number") {
          return;
        }
        if (snapshotRevRef.current === null || snapshotRevRef.current !== delta.base_rev) {
          void loadSnapshot();
          return;
        }
        snapshotRevRef.current = delta.rev;
        setSnapshot((prev) => {
          if (!prev) {
            void loadSnapshot();
            return prev;
          }
          let nextClients = prev.clients ?? [];
          if (
            (delta.clients && delta.clients.length > 0) ||
            (delta.removed_ids && delta.removed_ids.length > 0)
          ) {
            const removed = new Set(delta.removed_ids ?? []);
            const updates = new Map((delta.clients ?? []).map((c) => [c.id, c]));
            const seen = new Set<string>();
            const merged = [];
            for (const c of nextClients) {
              if (removed.has(c.id)) continue;
              const upd = updates.get(c.id);
              seen.add(c.id);
              // Preserve unchanged object references so React.memo skips re-rendering idle rows.
              merged.push(upd ?? c);
            }
            for (const c of delta.clients ?? []) {
              if (!seen.has(c.id) && !removed.has(c.id)) {
                merged.push(c);
              }
            }
            nextClients = merged;
          }
          return {
            ...prev,
            rev: delta.rev,
            clients: nextClients,
            ...(typeof delta.active_slots === "number"
              ? { active_slots: delta.active_slots }
              : {}),
            ...(typeof delta.max_slots === "number" ? { max_slots: delta.max_slots } : {}),
            ...(delta.multicast ? { multicast: delta.multicast } : {}),
            ...(delta.network ? { network: delta.network } : {}),
            ...(delta.server_time ? { server_time: delta.server_time } : {}),
          };
        });
      } catch {
        void loadSnapshot();
      }
    });
    es.addEventListener("console", (ev) => {
      try {
        const entry = JSON.parse((ev as MessageEvent).data) as ConsoleLogEntry;
        setConsoleLogs((prev) => [...prev.slice(-(maxConsoleEntriesRef.current - 1)), entry]);
      } catch {
        // ignore
      }
    });

    return () => {
      es.close();
    };
  }, [auth?.authenticated, loadSnapshot, loadConsoleLogs]);

  async function handleLogout() {
    try {
      await fetch("/api/auth/logout", { method: "POST" });
    } catch {
      // ignore
    }
    window.location.reload();
  }



  if (auth === null) {
    return (
      <div className="flex min-h-screen flex-col items-center justify-center gap-3 bg-background text-sm text-muted-foreground">
        {authError ? (
          <>
            <p className="text-destructive">Không thể kiểm tra trạng thái xác thực: {authError}</p>
            <Button variant="outline" size="sm" onClick={() => void checkAuthStatus()}>
              Thử kết nối lại
            </Button>
          </>
        ) : (
          "Đang kết nối máy chủ LAN Deploy..."
        )}
      </div>
    );
  }

  if (!auth.authenticated) {
    return (
      <>
        <ClientPortal
          office365Ready={Boolean(auth.office365_ready)}
          onLoginSuccess={(isLoopback) =>
            setAuth({ authenticated: true, is_loopback: isLoopback, has_admin_pin: true })
          }
        />
        <Toaster position="bottom-right" />
      </>
    );
  }

  const pendingPXE = (snapshot?.clients ?? []).filter((c) => c.state === "pending_approval").length;
  const onlineWin = getOnlineWinCount(snapshot);
  const activeNav = NAV_ITEMS.find((n) => n.id === section) ?? NAV_ITEMS[0];

  return (
    <SidebarProvider>
      <AppSidebar
        section={section}
        snapshot={snapshot}
        pendingPXE={pendingPXE}
        onlineWin={onlineWin}
        onNavigate={handleNavigate}
      />

      <SidebarInset>
        <header className="sticky top-0 z-30 flex h-14 shrink-0 items-center justify-between border-b border-border bg-background/95 px-4 backdrop-blur">
          <div className="flex items-center gap-2.5">
            <SidebarTrigger />
            <Separator orientation="vertical" className="h-4" />
            <h1 className="text-sm font-semibold">{activeNav?.label}</h1>
            {snapshot && (
              <Badge variant="outline" className="hidden font-mono text-xs sm:inline-flex">
                {formatDhcpMode(snapshot.dhcp_mode)} ·{" "}
                {snapshot.server_ip}:{snapshot.http_port}
              </Badge>
            )}
          </div>

          <div className="flex items-center gap-2">
            <Button
              size="icon"
              variant="ghost"
              onClick={() => setDark((d) => !d)}
              title="Đổi giao diện Sáng / Tối"
            >
              {dark ? <Sun className="size-4" /> : <Moon className="size-4" />}
            </Button>
            {!auth.is_loopback && (
              <Button size="sm" variant="outline" onClick={handleLogout}>
                <LogOut className="mr-1.5 size-3.5" />
                Đăng xuất
              </Button>
            )}
          </div>
        </header>

        <main className="mx-auto w-full max-w-7xl flex-1 p-4 sm:p-6">
          {!snapshot ? (
            <div className="py-12 text-center text-sm text-muted-foreground">
              Đang tải trạng thái máy chủ...
            </div>
          ) : section === "overview" ? (
            <OverviewView snapshot={snapshot} onNavigate={handleNavigate} />
          ) : section === "pxe" ? (
            <PXEWorkflowView
              snapshot={snapshot}
              activeSubtab={subtab}
              onSubtabChange={(t) => handleNavigate("pxe", t)}
              onRefreshSnapshot={loadSnapshot}
            />
          ) : section === "windows" ? (
            <WindowsLabView
              snapshot={snapshot}
              activeSubtab={subtab}
              onSubtabChange={(t) => handleNavigate("windows", t)}
              onRefreshSnapshot={loadSnapshot}
            />
          ) : (
            <SystemView
              snapshot={snapshot}
              activeSubtab={subtab}
              onSubtabChange={(t) => handleNavigate("system", t)}
              consoleLogs={consoleLogs}
              onRefreshConsole={loadConsoleLogs}
              onClearConsole={clearConsoleLogs}
              onRefreshSnapshot={loadSnapshot}
            />
          )}
        </main>
      </SidebarInset>

      <Toaster position="bottom-right" />
    </SidebarProvider>
  );
}

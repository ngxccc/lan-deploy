import { useCallback, useEffect, useState } from "react";
import {
  HardDrive,
  LayoutDashboard,
  LogOut,
  Menu,
  MonitorCheck,
  Moon,
  Settings,
  Sun,
  X,
} from "lucide-react";
import { Badge, Button, Toaster, toast } from "@/index";
import { ClientPortal } from "@/components/client-portal";
import { apiRequest } from "@/lib/api";
import type { AuthStatus, ConsoleLogEntry, ServerSnapshot } from "@/types/api";
import { OverviewView, type NavSection } from "@/views/overview-view";
import { PXEWorkflowView } from "@/views/pxe-workflow-view";
import { SystemView } from "@/views/system-view";
import { WindowsLabView } from "@/views/windows-lab-view";

const NAV_ITEMS: Array<{
  id: NavSection;
  label: string;
  sub: string;
  icon: typeof LayoutDashboard;
}> = [
  { id: "overview", label: "Tổng quan", sub: "Trạng thái & sẵn sàng", icon: LayoutDashboard },
  { id: "pxe", label: "Bung ảnh PXE", sub: "Cài mới phòng máy", icon: HardDrive },
  { id: "windows", label: "Phòng máy Windows", sub: "Tác vụ, LAN & UWF", icon: MonitorCheck },
  { id: "system", label: "Hệ thống", sub: "Mạng, PIN & Console", icon: Settings },
];

export function App() {
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [snapshot, setSnapshot] = useState<ServerSnapshot | null>(null);
  const [consoleLogs, setConsoleLogs] = useState<ConsoleLogEntry[]>([]);
  const [section, setSection] = useState<NavSection>("overview");
  const [subtabs, setSubtabs] = useState<Record<NavSection, string>>({
    overview: "",
    pxe: "queue",
    windows: "online",
    system: "network",
  });
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);
  const [dark, setDark] = useState(true);

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
  }, [dark]);

  const loadSnapshot = useCallback(async () => {
    try {
      const data = await apiRequest<ServerSnapshot>("/api/snapshot");
      setSnapshot(data);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Không thể tải dữ liệu máy chủ");
    }
  }, []);

  const loadConsoleLogs = useCallback(async () => {
    try {
      const data = await apiRequest<{ entries?: ConsoleLogEntry[] }>("/api/console/logs");
      if (Array.isArray(data?.entries)) {
        setConsoleLogs(data.entries);
      }
    } catch {
      // Ignore transient console fetch errors
    }
  }, []);

  const clearConsoleLogs = useCallback(async () => {
    try {
      await apiRequest("/api/console/clear", { method: "POST" });
      setConsoleLogs([]);
      toast.success("Đã xóa màn hình Console Server");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Lỗi xóa Console");
    }
  }, []);

  // Check Admin Auth on initial load
  useEffect(() => {
    let active = true;
    fetch("/api/auth/status", { cache: "no-store" })
      .then((r) => (r.ok ? r.json() : { authenticated: true, is_loopback: true, has_admin_pin: false }))
      .then((st: AuthStatus) => {
        if (active) setAuth(st);
      })
      .catch(() => {
        if (active) setAuth({ authenticated: true, is_loopback: true, has_admin_pin: false });
      });
    return () => {
      active = false;
    };
  }, []);

  // Start Snapshot + SSE only when authenticated
  useEffect(() => {
    if (!auth?.authenticated) return;
    loadSnapshot();
    loadConsoleLogs();

    const es = new EventSource("/api/events");
    es.onmessage = (ev) => {
      try {
        const parsed = JSON.parse(ev.data);
        if (parsed && typeof parsed === "object") {
          if ("dhcp_mode" in parsed && "config" in parsed) {
            setSnapshot(parsed as ServerSnapshot);
          }
        }
      } catch {
        // ignore non-JSON keepalive
      }
    };
    es.addEventListener("snapshot", (ev) => {
      try {
        setSnapshot(JSON.parse((ev as MessageEvent).data) as ServerSnapshot);
      } catch {
        // ignore
      }
    });
    es.addEventListener("console", (ev) => {
      try {
        const entry = JSON.parse((ev as MessageEvent).data) as ConsoleLogEntry;
        setConsoleLogs((prev) => [...prev.slice(-999), entry]);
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

  function handleNavigate(nextSection: NavSection, nextSubtab?: string) {
    setSection(nextSection);
    if (nextSubtab) {
      setSubtabs((prev) => ({ ...prev, [nextSection]: nextSubtab }));
    }
    setMobileMenuOpen(false);
  }

  if (auth === null) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-background text-sm text-muted-foreground">
        Đang kết nối máy chủ LAN Deploy...
      </div>
    );
  }

  if (!auth.authenticated) {
    return (
      <>
        <ClientPortal
          onLoginSuccess={(isLoopback) =>
            setAuth({ authenticated: true, is_loopback: isLoopback, has_admin_pin: true })
          }
        />
        <Toaster position="bottom-right" />
      </>
    );
  }

  const pendingPXE = (snapshot?.clients ?? []).filter((c) => c.state === "pending_approval").length;
  const onlineWin = (snapshot?.win_agents ?? []).filter((a) => a.state !== "offline").length;
  const activeNav = NAV_ITEMS.find((n) => n.id === section) ?? NAV_ITEMS[0];

  return (
    <div className="flex min-h-screen bg-background text-foreground">
      {/* Desktop Sidebar */}
      <aside className="hidden w-64 shrink-0 flex-col border-r border-border bg-card md:flex">
        <div className="flex h-14 items-center gap-2.5 border-b border-border px-4">
          <div className="flex size-8 items-center justify-center rounded-md bg-primary text-primary-foreground">
            <HardDrive className="size-4" />
          </div>
          <div className="leading-tight">
            <div className="text-sm font-bold tracking-tight">LAN Deploy</div>
            <div className="text-[11px] text-muted-foreground">PXE &amp; Lab Studio</div>
          </div>
        </div>

        <nav className="flex-1 space-y-1 p-3">
          {NAV_ITEMS.map((item) => {
            const Icon = item.icon;
            const isActive = section === item.id;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => handleNavigate(item.id)}
                className={`flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left transition ${
                  isActive
                    ? "bg-primary text-primary-foreground"
                    : "text-foreground/80 hover:bg-accent hover:text-foreground"
                }`}
              >
                <Icon className="size-4 shrink-0" />
                <div className="min-w-0 flex-1">
                  <div className="truncate text-sm font-medium">{item.label}</div>
                  <div
                    className={`truncate text-[11px] ${
                      isActive ? "text-primary-foreground/75" : "text-muted-foreground"
                    }`}
                  >
                    {item.sub}
                  </div>
                </div>
                {item.id === "pxe" && pendingPXE > 0 && (
                  <Badge variant={isActive ? "secondary" : "default"} className="text-[11px]">
                    {pendingPXE}
                  </Badge>
                )}
                {item.id === "windows" && onlineWin > 0 && (
                  <Badge variant={isActive ? "secondary" : "outline"} className="text-[11px]">
                    {onlineWin}
                  </Badge>
                )}
              </button>
            );
          })}
        </nav>

        <div className="border-t border-border p-3 text-xs text-muted-foreground">
          <div className="flex items-center justify-between">
            <span className="font-mono">{snapshot?.server_ip || "--"}</span>
            <Badge variant={snapshot?.pxe_active ? "default" : "destructive"} className="text-[10px]">
              {snapshot?.pxe_active ? "PXE ON" : "PXE OFF"}
            </Badge>
          </div>
        </div>
      </aside>

      {/* Mobile Drawer */}
      {mobileMenuOpen && (
        <div className="fixed inset-0 z-50 flex md:hidden">
          <div
            className="fixed inset-0 bg-black/60"
            onClick={() => setMobileMenuOpen(false)}
          />
          <aside className="relative z-10 flex w-64 flex-col bg-card p-3 shadow-xl">
            <div className="mb-3 flex items-center justify-between px-2">
              <span className="font-bold">LAN Deploy</span>
              <Button size="icon" variant="ghost" onClick={() => setMobileMenuOpen(false)}>
                <X className="size-4" />
              </Button>
            </div>
            <nav className="space-y-1">
              {NAV_ITEMS.map((item) => {
                const Icon = item.icon;
                const isActive = section === item.id;
                return (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => handleNavigate(item.id)}
                    className={`flex w-full items-center gap-3 rounded-lg px-3 py-2.5 text-left text-sm font-medium ${
                      isActive
                        ? "bg-primary text-primary-foreground"
                        : "text-foreground/80 hover:bg-accent"
                    }`}
                  >
                    <Icon className="size-4" />
                    {item.label}
                  </button>
                );
              })}
            </nav>
          </aside>
        </div>
      )}

      {/* Main Content Area */}
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="sticky top-0 z-30 flex h-14 items-center justify-between border-b border-border bg-background/95 px-4 backdrop-blur">
          <div className="flex items-center gap-3">
            <Button
              size="icon"
              variant="ghost"
              className="md:hidden"
              onClick={() => setMobileMenuOpen(true)}
            >
              <Menu className="size-5" />
            </Button>
            <h1 className="text-base font-semibold">{activeNav.label}</h1>
            {snapshot && (
              <Badge variant="outline" className="hidden font-mono text-xs sm:inline-flex">
                {snapshot.dhcp_mode === "standalone" ? "Standalone DHCP" : "ProxyDHCP"} ·{" "}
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
              activeSubtab={subtabs.pxe}
              onSubtabChange={(t) => setSubtabs((prev) => ({ ...prev, pxe: t }))}
              onRefreshSnapshot={loadSnapshot}
            />
          ) : section === "windows" ? (
            <WindowsLabView
              snapshot={snapshot}
              activeSubtab={subtabs.windows}
              onSubtabChange={(t) => setSubtabs((prev) => ({ ...prev, windows: t }))}
              onRefreshSnapshot={loadSnapshot}
            />
          ) : (
            <SystemView
              snapshot={snapshot}
              activeSubtab={subtabs.system}
              onSubtabChange={(t) => setSubtabs((prev) => ({ ...prev, system: t }))}
              consoleLogs={consoleLogs}
              onRefreshConsole={loadConsoleLogs}
              onClearConsole={clearConsoleLogs}
              onRefreshSnapshot={loadSnapshot}
            />
          )}
        </main>
      </div>

      <Toaster position="bottom-right" />
    </div>
  );
}

import { describe, expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import goldenRaw from "../test-fixtures/server-snapshot.json";
import type { ServerSnapshot } from "../types/api";
import { BuiltinTaskPicker } from "../components/builtin-task-picker";
import { WingetAppPicker } from "../components/winget-app-picker";
import { OverviewView } from "./overview-view";
import { PXEQueueTab } from "./pxe/queue-tab";
import { PXEConfigTab } from "./pxe/config-tab";
import { PXEPostInstallTab } from "./pxe/postinstall-tab";
import { WindowsLabView } from "./windows-lab-view";
import { LANScanTab } from "./windows/lan-scan-tab";
import { SystemView } from "./system-view";

const snapshot = goldenRaw as unknown as ServerSnapshot;
const noop = () => {};
const decodeHTML = (s: string) =>
  s
    .replaceAll("&amp;", "&")
    .replaceAll("&lt;", "<")
    .replaceAll("&gt;", ">")
    .replaceAll("&quot;", '"')
    .replaceAll("&#x27;", "'");

describe("Golden Go ServerSnapshot render smoke tests", () => {
  test("BuiltinTaskPicker renders every Go BuiltinTask title non-empty and localized group headings", () => {
    const tasks = snapshot.post_install?.builtin_tasks ?? [];
    expect(tasks.length).toBeGreaterThanOrEqual(25);

    const html = renderToStaticMarkup(
      <BuiltinTaskPicker tasks={tasks} selected={[]} onToggle={noop} />
    );

    const decoded = decodeHTML(html);
    for (const task of tasks) {
      expect(task.title.trim().length).toBeGreaterThan(0);
      expect(decoded).toContain(task.title);
    }
    expect(html).toContain("Giao diện, Bàn phím, Trải nghiệm");
    expect(html).not.toContain(">ui_input<");
    expect(html).not.toContain(">UI_INPUT<");
  });

  test("WingetAppPicker renders every Go WingetPreset title non-empty", () => {
    const presets = snapshot.post_install?.winget_presets ?? [];
    expect(presets.length).toBeGreaterThan(0);

    const html = renderToStaticMarkup(
      <WingetAppPicker
        presets={presets}
        selected={[]}
        onToggle={noop}
        customValue=""
        onCustomChange={noop}
      />
    );

    const decoded = decodeHTML(html);
    for (const preset of presets) {
      expect(preset.title.trim().length).toBeGreaterThan(0);
      expect(decoded).toContain(preset.title);
    }
  });

  test("OverviewView renders live snapshot counts without undefined placeholders", () => {
    const html = renderToStaticMarkup(
      <OverviewView snapshot={snapshot} onNavigate={noop} />
    );
    expect(html).toContain("192.168.1.126");
    expect(html).toContain("Win11_Lab.wim");
    expect(html).not.toContain("undefined");
    expect(html).not.toContain("NaN");
  });

  test("PXEQueueTab renders Approve buttons, Multicast waiting alert, and full error_message", () => {
    const html = renderToStaticMarkup(
      <PXEQueueTab
        snapshot={snapshot}
        selectedDisks={{}}
        onSelectDisk={noop}
        onApproveClient={noop}
        onApproveAll={noop}
        onClientAction={noop}
        onInspectHardware={noop}
        onOpenLogs={noop}
        onMulticastAction={noop}
      />
    );

    expect(html).toContain("Duyệt tất cả (1)");
    expect(html).toContain(">Duyệt<");
    expect(html).toContain(">Từ chối<");
    expect(html).toContain(">Duyệt lại<");
    expect(html).toContain("Phát sóng ngay");
    expect(html).toContain("Đang chờ gom máy (3 máy chờ)");
    expect(html).toContain(
      "image restore failed: stage 1 (/tmp/lan-deploy/bin/imagel): exit status 127"
    );
    expect(html).not.toContain("undefined");
  });

  test("PXEConfigTab uses Go full_c layout value instead of stale single_c", () => {
    const html = renderToStaticMarkup(
      <PXEConfigTab
        draft={snapshot.config}
        images={snapshot.images}
        isProxy={true}
        saving={false}
        smbPasswordInput=""
        clearSmbPassword={false}
        onSmbPasswordChange={noop}
        onClearSmbPasswordChange={noop}
        onPatchDraft={noop}
        onAddPartition={noop}
        onUpdatePartition={noop}
        onRemovePartition={noop}
        onAutoShareSMB={noop}
        onSave={noop}
      />
    );

    expect(html).toContain("Gộp 1 ổ C: duy nhất (toàn bộ đĩa)");
    expect(html).not.toContain("single_c");
    expect(html).not.toContain("<select");
  });

  test("PXEPostInstallTab renders Office 365 ready state and size from Go Office365Status", () => {
    const html = renderToStaticMarkup(
      <PXEPostInstallTab
        snapshot={snapshot}
        draft={snapshot.config}
        saving={false}
        wingetCustomText=""
        onWingetCustomChange={noop}
        onPatchPostInstall={noop}
        onToggleItem={noop}
        onDownloadOffice365={noop}
        onSave={noop}
      />
    );

    expect(html).toContain("Bộ cài sẵn sàng");
    expect(html).toContain("3.0 GB");
  });

  test("WindowsLabView renders busy WinAgent state and progress bar", () => {
    const html = renderToStaticMarkup(
      <WindowsLabView
        snapshot={snapshot}
        activeSubtab="online"
        onSubtabChange={noop}
        onRefreshSnapshot={noop}
      />
    );

    expect(html).toContain("PC-10");
    expect(html).toContain("Đang chạy");
    expect(html).toContain("Installing Google.Chrome");
    expect(html).toContain("UWF: Đang đóng băng");
  });

  test("LANScanTab renders ping_rtt_ms, known_name, and firewall_suspected from Go LANScanHost", () => {
    const html = renderToStaticMarkup(
      <LANScanTab lanScan={snapshot.lan_scan} onRefreshSnapshot={noop} />
    );

    expect(html).toContain("May-Chu");
    expect(html).toContain("1.2 ms");
    expect(html).toContain("Nghi chặn Firewall");
    expect(html).toContain("RDP 3389");
    expect(html).not.toContain("undefined");
  });

  test("SystemView renders ServerUpdateStatus component badges accurately", () => {
    const html = renderToStaticMarkup(
      <SystemView
        snapshot={snapshot}
        activeSubtab="security"
        onSubtabChange={noop}
        consoleLogs={[]}
        onRefreshConsole={noop}
        onClearConsole={noop}
        onRefreshSnapshot={noop}
      />
    );

    expect(html).toContain("lan-deploy.exe");
    expect(html).toContain("bootassets/initramfs.cpio.gz");
    expect(html).toContain("Cần cập nhật");
  });

  test("PXEQueueTab renders MulticastProbeReport details and full current_step without truncate", () => {
    const longStep = "Waiting for Windows Post-Install drivers & scripts (installing NVIDIA display driver 560.94)";
    const customSnapshot: ServerSnapshot = {
      ...snapshot,
      clients: (snapshot.clients ?? []).map((c, idx) =>
        idx === 0 ? { ...c, current_step: longStep } : c
      ),
      network: {
        ...snapshot.network,
        multicast_probe: {
          status: "degraded",
          socket_ok: true,
          checked_at: "2026-12-19T10:00:00Z",
          summary: "2/2 máy nhận gói Multicast nhưng tỉ lệ mất gói 2.4%",
          recommendation: "Kiểm tra IGMP Snooping trên switch hoặc hạ bitrate.",
          total_clients: 2,
          reachable_clients: 2,
          avg_loss_percent: 2.4,
          min_throughput_mbps: 68.5,
          clients: [
            {
              client_id: "c-01",
              display_name: "PC-01",
              link_speed_mbps: 1000,
              packets_sent: 100,
              packets_received: 98,
              loss_percent: 2.0,
              throughput_mbps: 72.3,
              rtt_ms: 1.4,
              status: "degraded",
            },
          ],
        },
      },
    };

    const html = renderToStaticMarkup(
      <PXEQueueTab
        snapshot={customSnapshot}
        selectedDisks={{}}
        onSelectDisk={noop}
        onApproveClient={noop}
        onApproveAll={noop}
        onClientAction={noop}
        onInspectHardware={noop}
        onOpenLogs={noop}
        onMulticastAction={noop}
      />
    );
    const decoded = decodeHTML(html);

    expect(decoded).toContain("Kết quả đo Multicast");
    expect(decoded).toContain("2/2 máy nhận gói Multicast nhưng tỉ lệ mất gói 2.4%");
    expect(decoded).toContain("Kiểm tra IGMP Snooping trên switch hoặc hạ bitrate.");
    expect(decoded).toContain("PC-01");
    expect(decoded).toContain("98/100");
    expect(decoded).toContain("72.3 MB/s");
    expect(decoded).toContain(longStep);
    expect(html).not.toContain("max-w-[260px] truncate");
  });
});

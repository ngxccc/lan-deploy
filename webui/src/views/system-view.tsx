import { Network, ScrollText, Shield } from "lucide-react";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/index";
import type { ConsoleLogEntry, ServerSnapshot } from "@/types/api";
import { ConsoleLogsTab } from "@/views/system/console-logs-tab";
import { NetworkTab } from "@/views/system/network-tab";
import { SecurityUpdateTab } from "@/views/system/security-update-tab";

interface SystemViewProps {
  snapshot: ServerSnapshot;
  activeSubtab: string;
  onSubtabChange: (tab: string) => void;
  consoleLogs: ConsoleLogEntry[];
  onRefreshConsole: () => void;
  onClearConsole: () => void;
  onRefreshSnapshot: () => void;
}

export function SystemView({
  snapshot,
  activeSubtab,
  onSubtabChange,
  consoleLogs,
  onRefreshConsole,
  onClearConsole,
  onRefreshSnapshot,
}: SystemViewProps) {
  const tabValue = ["network", "security", "logs"].includes(activeSubtab)
    ? activeSubtab
    : "network";

  return (
    <Tabs value={tabValue} onValueChange={onSubtabChange} className="space-y-4">
      <TabsList>
        <TabsTrigger value="network">
          <Network className="mr-1.5 size-4" />
          Mạng PXE
        </TabsTrigger>
        <TabsTrigger value="security">
          <Shield className="mr-1.5 size-4" />
          Bảo mật, Cập nhật
        </TabsTrigger>
        <TabsTrigger value="logs">
          <ScrollText className="mr-1.5 size-4" />
          Nhật ký Console
        </TabsTrigger>
      </TabsList>

      <TabsContent value="network" className="space-y-4">
        <NetworkTab snapshot={snapshot} onRefreshSnapshot={onRefreshSnapshot} />
      </TabsContent>

      <TabsContent value="security" className="space-y-4">
        <SecurityUpdateTab snapshot={snapshot} onRefreshSnapshot={onRefreshSnapshot} />
      </TabsContent>

      <TabsContent value="logs" className="space-y-4">
        <ConsoleLogsTab
          consoleLogs={consoleLogs}
          active={tabValue === "logs"}
          onRefreshConsole={onRefreshConsole}
          onClearConsole={onClearConsole}
        />
      </TabsContent>
    </Tabs>
  );
}

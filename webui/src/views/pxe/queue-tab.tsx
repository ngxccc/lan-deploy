import { useCallback, useState } from "react";
import {
  Card,
  CardContent,
  Table,
  TableBody,
  TableHead,
  TableHeader,
  TableRow,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { countPendingDeployClients } from "@/lib/pxe-utils";
import type { PXEClientAction } from "@/lib/server-client";
import type {
  ClientLayoutOverride,
  ClientStatus,
  ServerSnapshot,
  StartCaptureRequest,
} from "@/types/api";
import { CaptureDialog } from "./capture-dialog";
import { LayoutOverrideDialog } from "./layout-override-dialog";
import { MulticastPanels } from "./multicast-panels";
import { QueueClientRow } from "./queue-client-row";
import { QueueToolbar } from "./queue-toolbar";
import { TBIPickerDialog } from "./tbi-picker-dialog";

interface PXEQueueTabProps {
  snapshot: ServerSnapshot;
  selectedDisks: Record<string, string>;
  probingMulticast?: boolean;
  togglingMulticast?: boolean;
  onToggleMulticast?: (enabled: boolean) => void;
  onSelectDisk: (clientId: string, diskPath: string) => void;
  onApproveClient: (
    client: ClientStatus,
    opts?: { force_unicast?: boolean; allow_removable_disk?: boolean }
  ) => void;
  onSetClientLayout?: (
    client: ClientStatus,
    override: ClientLayoutOverride | null
  ) => Promise<void> | void;
  onStartCapture?: (client: ClientStatus, req: StartCaptureRequest) => void;
  onAutoShareCapturesSMB?: () => void;
  onApproveAll: () => void;
  onClientAction: (client: ClientStatus, action: PXEClientAction) => void;
  onInspectHardware: (client: ClientStatus) => void;
  onOpenLogs: (client: ClientStatus) => void;
  onMulticastAction: (
    endpoint: "/api/multicast/start" | "/api/multicast/cancel" | "/api/multicast/probe",
    label: string
  ) => void;
  onProbeAllNetwork?: () => void;
}

export function PXEQueueTab({
  snapshot,
  selectedDisks,
  probingMulticast = false,
  togglingMulticast = false,
  onToggleMulticast,
  onSelectDisk,
  onApproveClient,
  onSetClientLayout,
  onStartCapture,
  onAutoShareCapturesSMB,
  onApproveAll,
  onClientAction,
  onInspectHardware,
  onOpenLogs,
  onMulticastAction,
  onProbeAllNetwork,
}: PXEQueueTabProps) {
  const [allowUSBByClient, setAllowUSBByClient] = useState<Record<string, boolean>>({});
  const [captureClient, setCaptureClient] = useState<ClientStatus | null>(null);
  const [tbiPickerClient, setTbiPickerClient] = useState<ClientStatus | null>(null);
  const [layoutClient, setLayoutClient] = useState<ClientStatus | null>(null);

  const handleAllowUSBChange = useCallback((id: string, allow: boolean) => {
    setAllowUSBByClient((prev) => ({ ...prev, [id]: allow }));
  }, []);

  const clients = snapshot.clients ?? [];
  const terabyteAvailable = (snapshot.plugins ?? []).some(
    (p) => p.engine === "terabyte" && p.available
  );
  const mc = snapshot.multicast;
  const mcProbe = snapshot.network?.multicast_probe;
  const isProbing = probingMulticast || mcProbe?.status === "running";
  const pendingCount = countPendingDeployClients(clients);

  return (
    <div className="space-y-4">
      <MulticastPanels snapshot={snapshot} onMulticastAction={onMulticastAction} />

      <Card>
        <QueueToolbar
          snapshot={snapshot}
          clientCount={clients.length}
          pendingCount={pendingCount}
          isProbing={isProbing}
          togglingMulticast={togglingMulticast}
          onToggleMulticast={onToggleMulticast}
          onProbeAllNetwork={onProbeAllNetwork}
          onProbeMulticast={() =>
            onMulticastAction("/api/multicast/probe", "Đã chạy kiểm tra sẵn sàng Multicast")
          }
          onApproveAll={onApproveAll}
        />
        <CardContent>
          {clients.length === 0 ? (
            <EmptyState>
              Chưa có máy trạm nào boot vào PXE. Khởi động máy trạm bằng Network Boot (F12) để máy tự đăng ký vào hàng đợi.
            </EmptyState>
          ) : (
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Máy / MAC / IP</TableHead>
                  <TableHead>Ổ đĩa đích</TableHead>
                  <TableHead>Trạng thái</TableHead>
                  <TableHead className="pr-0 text-right">Thao tác</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {clients.map((c) => (
                  <QueueClientRow
                    key={c.id}
                    client={c}
                    selectedDisk={selectedDisks[c.id]}
                    allowUSB={Boolean(allowUSBByClient[c.id])}
                    multicastEnabled={snapshot.config.multicast_enabled}
                    multicastActive={mc.active}
                    onSelectDisk={onSelectDisk}
                    onAllowUSBChange={handleAllowUSBChange}
                    onApproveClient={onApproveClient}
                    onClientAction={onClientAction}
                    onInspectHardware={onInspectHardware}
                    onOpenLogs={onOpenLogs}
                    onOpenCapture={setCaptureClient}
                    onOpenTBIPicker={setTbiPickerClient}
                    onOpenLayoutDialog={setLayoutClient}
                  />
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <CaptureDialog
        client={captureClient}
        snapshot={snapshot}
        terabyteAvailable={terabyteAvailable}
        onClose={() => setCaptureClient(null)}
        onStartCapture={onStartCapture}
        onAutoShareCapturesSMB={onAutoShareCapturesSMB}
      />

      <TBIPickerDialog
        client={tbiPickerClient}
        onClose={() => setTbiPickerClient(null)}
      />

      <LayoutOverrideDialog
        client={layoutClient}
        snapshot={snapshot}
        selectedDisks={selectedDisks}
        onClose={() => setLayoutClient(null)}
        onSetClientLayout={onSetClientLayout}
      />
    </div>
  );
}

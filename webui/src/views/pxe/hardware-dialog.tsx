import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/index";
import { formatRAM } from "@/lib/api";
import { clientLabel, formatDiskLabel } from "@/lib/pxe-utils";
import type { ClientStatus } from "@/types/api";

interface HardwareDialogProps {
  client: ClientStatus | null;
  onClose: () => void;
}

export function HardwareDialog({ client, onClose }: HardwareDialogProps) {
  return (
    <Dialog open={Boolean(client)} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>
            Thông số phần cứng — {client ? clientLabel(client) : ""}
          </DialogTitle>
          <DialogDescription>
            {client?.registration.model || client?.registration.board_name || "Máy trạm PXE"}
          </DialogDescription>
        </DialogHeader>
        {client && (
          <div className="space-y-3 text-sm">
            <div className="grid grid-cols-2 gap-x-4 gap-y-2 border-y border-border py-3 text-xs">
              <div><strong>IP:</strong> {client.registration.ip}</div>
              <div><strong>MAC:</strong> {client.registration.mac}</div>
              <div><strong>CPU:</strong> {client.registration.cpu_model || "--"}</div>
              <div><strong>RAM:</strong> {formatRAM(client.registration.ram_bytes)}</div>
              <div><strong>Firmware:</strong> {client.registration.firmware}</div>
              <div><strong>NIC Link:</strong> {client.registration.nic?.speed_mbps || "--"} Mbps</div>
            </div>
            <div className="space-y-1.5">
              <div className="text-xs font-semibold uppercase text-muted-foreground">
                Ổ đĩa phát hiện
              </div>
              <div className="divide-y divide-border/60">
                {(client.registration.disks ?? []).map((d) => (
                  <div key={d.path} className="py-1.5 font-mono text-xs">
                    {formatDiskLabel(d, { includePartTable: true })}
                  </div>
                ))}
              </div>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

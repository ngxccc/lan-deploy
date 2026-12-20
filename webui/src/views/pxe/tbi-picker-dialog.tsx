import { useState } from "react";
import {
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  toast,
} from "@/index";
import { apiRequest } from "@/lib/api";
import type { ClientStatus } from "@/types/api";

interface TBIPickerDialogProps {
  client: ClientStatus | null;
  onClose: () => void;
}

export function TBIPickerDialog({ client: tbiPickerClient, onClose }: TBIPickerDialogProps) {
  const [tbiSubmitting, setTbiSubmitting] = useState(false);
  const setTbiPickerClient = (next: ClientStatus | null) => {
    if (!next) onClose();
  };

  async function submitPartition(partId: string) {
    if (!tbiPickerClient) return;
    setTbiSubmitting(true);
    try {
      await apiRequest(`/api/clients/${encodeURIComponent(tbiPickerClient.id)}/select-tbi-partition`, {
        method: "POST",
        body: JSON.stringify({ part_id: partId }),
      });
      toast.success(
        partId === "all"
          ? "Đã chọn restore toàn bộ phân vùng .tbi"
          : `Đã chọn phân vùng ${partId}`
      );
      setTbiPickerClient(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Chọn phân vùng .tbi thất bại");
    } finally {
      setTbiSubmitting(false);
    }
  }

  return (
      <Dialog open={Boolean(tbiPickerClient)} onOpenChange={(open) => { if (!open) setTbiPickerClient(null); }}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>Chọn phân vùng trong file .tbi</DialogTitle>
            <DialogDescription>
              Máy trạm {tbiPickerClient?.display_name || tbiPickerClient?.id} phát hiện{" "}
              {tbiPickerClient?.tbi_partitions?.length ?? 0} phân vùng trong file ảnh .tbi. Chọn một phân vùng cụ thể hoặc restore tất cả.
            </DialogDescription>
          </DialogHeader>
          <div className="max-h-72 space-y-2 overflow-y-auto py-2">
            {(tbiPickerClient?.tbi_partitions ?? []).map((p) => (
              <Button
                key={p.id}
                variant="outline"
                className="h-auto w-full justify-start py-2 text-left font-mono text-xs"
                disabled={tbiSubmitting || !tbiPickerClient}
                onClick={() => void submitPartition(p.id)}
              >
                <span className="mr-2 font-semibold text-primary">{p.id}</span>
                <span className="truncate text-muted-foreground">{p.label || p.raw_line || ""}</span>
              </Button>
            ))}
          </div>
          <DialogFooter className="flex-row justify-between sm:justify-between">
            <Button variant="outline" disabled={tbiSubmitting} onClick={() => setTbiPickerClient(null)}>
              Đóng
            </Button>
            <Button
              disabled={tbiSubmitting || !tbiPickerClient}
              onClick={() => void submitPartition("all")}
            >
              Chọn tất cả (toàn bộ ảnh)
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
  );
}

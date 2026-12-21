import { Plus, Trash2 } from "lucide-react";
import { Button, Input } from "@/index";
import { CheckboxField } from "@/components/checkbox-field";
import type { CustomPartitionSpec } from "@/types/api";

const DRIVE_LETTERS = ["C", "D", "E", "F"] as const;
const DEFAULT_LABELS = ["Windows", "Data", "Apps", "Backup"] as const;

interface CustomPartitionEditorProps {
  partitions: CustomPartitionSpec[];
  title?: string;
  onChange: (next: CustomPartitionSpec[]) => void;
}

export function CustomPartitionEditor({
  partitions,
  title = "Phân vùng tùy chỉnh (tối đa 4 ổ: C:, D:, E:, F:)",
  onChange,
}: CustomPartitionEditorProps) {
  function handleAdd() {
    if (partitions.length >= 4) return;
    onChange([
      ...partitions.map((item) => ({ ...item, fill_remaining: false })),
      {
        label: DEFAULT_LABELS[partitions.length] ?? `Data${partitions.length}`,
        size_gb: 30,
        fill_remaining: true,
      },
    ]);
  }

  function handleUpdate(idx: number, patch: Partial<CustomPartitionSpec>) {
    onChange(partitions.map((item, i) => (i === idx ? { ...item, ...patch } : item)));
  }

  function handleToggleFillRemaining(idx: number, checked: boolean) {
    onChange(
      partitions.map((item, i) =>
        i === idx
          ? { ...item, fill_remaining: checked, size_gb: checked ? 0 : item.size_gb || 30 }
          : checked
            ? { ...item, fill_remaining: false }
            : item
      )
    );
  }

  function handleRemove(idx: number) {
    if (idx === 0) return;
    onChange(partitions.filter((_, i) => i !== idx));
  }

  return (
    <div className="space-y-2.5 border-t border-border pt-3">
      <div className="flex items-center justify-between">
        <span className="text-xs font-medium text-muted-foreground">{title}</span>
        <Button size="sm" variant="outline" disabled={partitions.length >= 4} onClick={handleAdd}>
          <Plus className="mr-1 size-3.5" />
          Thêm ổ
        </Button>
      </div>
      {partitions.map((part, idx) => {
        const letter = DRIVE_LETTERS[idx] || "?";
        return (
          <div key={idx} className="grid grid-cols-12 items-center gap-2">
            <span className="col-span-1 font-mono text-xs font-semibold">{letter}:</span>
            <Input
              className="col-span-4 h-8 text-xs"
              value={part.label}
              placeholder="Nhãn ổ"
              onChange={(e) => handleUpdate(idx, { label: e.target.value })}
            />
            <Input
              className="col-span-3 h-8 text-xs"
              type="number"
              min={1}
              disabled={Boolean(part.fill_remaining)}
              value={part.fill_remaining ? "" : part.size_gb}
              placeholder={part.fill_remaining ? "Phần còn lại" : "GB"}
              onChange={(e) => handleUpdate(idx, { size_gb: parseInt(e.target.value, 10) || 0 })}
            />
            <CheckboxField
              checked={Boolean(part.fill_remaining)}
              onCheckedChange={(v) => handleToggleFillRemaining(idx, v)}
              className="col-span-3 gap-1.5 text-[11px] text-muted-foreground"
              label="Còn lại"
            />
            <div className="col-span-1 flex justify-end">
              {idx > 0 && (
                <Button
                  size="icon-sm"
                  variant="ghost"
                  aria-label="Xóa phân vùng"
                  onClick={() => handleRemove(idx)}
                >
                  <Trash2 className="size-3.5 text-destructive" />
                </Button>
              )}
            </div>
          </div>
        );
      })}
    </div>
  );
}

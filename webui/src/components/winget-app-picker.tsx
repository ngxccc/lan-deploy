import { Checkbox, Input, Label } from "@/index";
import type { WingetPresetSpec } from "@/types/api";

interface WingetAppPickerProps {
  label?: string;
  presets: WingetPresetSpec[];
  selected: string[];
  onToggle: (id: string) => void;
  customValue: string;
  onCustomChange: (value: string) => void;
  customPlaceholder?: string;
}

export function WingetAppPicker({
  label = "Ứng dụng cài tự động (Winget-Lite Direct HTTPS)",
  presets,
  selected,
  onToggle,
  customValue,
  onCustomChange,
  customPlaceholder = "Thêm Winget Package ID khác (VD: VideoLAN.VLC, 7zip.7zip)",
}: WingetAppPickerProps) {
  return (
    <div className="space-y-2">
      <Label>{label}</Label>
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
        {presets.map((p) => (
          <label
            key={p.id}
            title={p.description || p.title}
            className="flex cursor-pointer items-center gap-2 rounded-md border border-border px-3 py-2 text-xs hover:bg-muted/40"
          >
            <Checkbox
              checked={selected.includes(p.id)}
              onCheckedChange={() => onToggle(p.id)}
            />
            <span className="truncate font-medium">{p.title}</span>
          </label>
        ))}
      </div>
      <Input
        placeholder={customPlaceholder}
        value={customValue}
        onChange={(e) => onCustomChange(e.target.value)}
      />
    </div>
  );
}

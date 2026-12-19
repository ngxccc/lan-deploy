import { Checkbox, Input, Label } from "@/index";
import { cn } from "@/lib/utils";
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
    <div className="space-y-3">
      <Label>{label}</Label>
      <div className="grid grid-cols-1 gap-x-4 gap-y-1 sm:grid-cols-2 lg:grid-cols-3">
        {presets.map((p) => {
          const isChecked = selected.includes(p.id);
          return (
            <label
              key={p.id}
              title={p.description || p.title}
              className={cn(
                "flex cursor-pointer items-center gap-2.5 px-2 py-1.5 text-xs transition-colors hover:bg-muted/50",
                isChecked && "bg-muted/40 text-foreground"
              )}
            >
              <Checkbox
                checked={isChecked}
                onCheckedChange={() => onToggle(p.id)}
              />
              <span className="truncate font-medium">{p.title}</span>
            </label>
          );
        })}
      </div>
      <Input
        placeholder={customPlaceholder}
        value={customValue}
        onChange={(e) => onCustomChange(e.target.value)}
      />
    </div>
  );
}

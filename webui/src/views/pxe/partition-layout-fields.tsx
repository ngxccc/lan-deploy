import { Input, Label } from "@/index";
import { CheckboxField } from "@/components/checkbox-field";
import { SelectField, type SelectOption } from "@/components/select-field";
import type { CustomPartitionSpec, LayoutMode } from "@/types/api";
import { CustomPartitionEditor } from "./custom-partition-editor";

export type LayoutModeValue = LayoutMode | "default";

const BASE_LAYOUT_OPTIONS: SelectOption[] = [
  { value: "split_cd", label: "Chia 2 ổ C: (Windows) + D: (Data)" },
  { value: "full_c", label: "Gộp 1 ổ C: duy nhất (toàn bộ đĩa)" },
  { value: "custom", label: "Tùy chỉnh nhiều phân vùng (1–4 ổ)" },
];

const OVERRIDE_LAYOUT_OPTIONS: SelectOption[] = [
  { value: "default", label: "Dùng theo cấu hình chung" },
  { value: "full_c", label: "Gộp 1 ổ C: duy nhất (Full C:)" },
  { value: "split_cd", label: "Chia 2 ổ C: + D: (tùy chỉnh dung lượng C:)" },
  { value: "custom", label: "Tùy chỉnh nhiều phân vùng (1–4 ổ)" },
];

interface PartitionLayoutFieldsProps {
  mode: LayoutModeValue;
  cSizeGb: number;
  customPartitions: CustomPartitionSpec[];
  includeDefaultOption?: boolean;
  allowScaleDown?: boolean;
  selectId?: string;
  cSizeInputId?: string;
  selectLabel?: string;
  cSizeLabel?: string;
  cSizeDefaultFallback?: number;
  onModeChange: (mode: LayoutModeValue) => void;
  onCSizeChange: (gb: number) => void;
  onCustomPartitionsChange: (next: CustomPartitionSpec[]) => void;
  onAllowScaleDownChange?: (checked: boolean) => void;
}

export function PartitionLayoutFields({
  mode,
  cSizeGb,
  customPartitions,
  includeDefaultOption = false,
  allowScaleDown,
  selectId,
  cSizeInputId = "pxe-c-size",
  selectLabel = "Kiểu chia phân vùng",
  cSizeLabel = "Dung lượng ổ C: (GB)",
  cSizeDefaultFallback = 100,
  onModeChange,
  onCSizeChange,
  onCustomPartitionsChange,
  onAllowScaleDownChange,
}: PartitionLayoutFieldsProps) {
  const options = includeDefaultOption ? OVERRIDE_LAYOUT_OPTIONS : BASE_LAYOUT_OPTIONS;

  return (
    <div className="space-y-4">
      <div className="space-y-1.5">
        <Label htmlFor={selectId}>{selectLabel}</Label>
        <SelectField
          id={selectId}
          value={mode}
          options={options}
          onValueChange={(v) => onModeChange(v as LayoutModeValue)}
        />
      </div>

      {mode === "split_cd" && (
        <div className="space-y-2.5">
          <div className={includeDefaultOption ? "space-y-1.5" : "max-w-xs space-y-1.5"}>
            <Label htmlFor={cSizeInputId}>{cSizeLabel}</Label>
            <Input
              id={cSizeInputId}
              type="number"
              min={20}
              max={4000}
              value={cSizeGb}
              onChange={(e) =>
                onCSizeChange(parseInt(e.target.value, 10) || cSizeDefaultFallback)
              }
            />
          </div>
          {onAllowScaleDownChange && (
            <CheckboxField
              checked={Boolean(allowScaleDown)}
              onCheckedChange={onAllowScaleDownChange}
              className="text-muted-foreground"
              label="Cho phép tự co giãn dung lượng ổ C: (tự chuyển sang Full C: khi ổ đĩa máy trạm nhỏ hơn cấu hình)"
            />
          )}
        </div>
      )}

      {mode === "custom" && (
        <CustomPartitionEditor
          partitions={customPartitions}
          onChange={onCustomPartitionsChange}
        />
      )}
    </div>
  );
}

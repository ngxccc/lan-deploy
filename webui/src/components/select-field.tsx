import type { ReactNode } from "react";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/index";

export interface SelectOption {
  value: string;
  label: ReactNode;
  selectedLabel?: ReactNode;
  disabled?: boolean;
}

export interface SelectFieldProps {
  value: string;
  onValueChange: (value: string) => void;
  options: SelectOption[];
  id?: string;
  placeholder?: string;
  disabled?: boolean;
  size?: "sm" | "default";
  triggerClassName?: string;
  contentClassName?: string;
  "aria-label"?: string;
}

export function SelectField({
  value,
  onValueChange,
  options,
  id,
  placeholder,
  disabled,
  size = "default",
  triggerClassName,
  contentClassName,
  "aria-label": ariaLabel,
}: SelectFieldProps) {
  const selected = options.find((opt) => opt.value === value);
  const display = selected ? (selected.selectedLabel ?? selected.label) : placeholder ?? value;

  return (
    <Select
      value={value}
      disabled={disabled}
      onValueChange={(next) => {
        if (next !== null) onValueChange(next);
      }}
    >
      <SelectTrigger
        id={id}
        size={size}
        className={triggerClassName}
        aria-label={ariaLabel}
      >
        <SelectValue>{display}</SelectValue>
      </SelectTrigger>
      <SelectContent className={contentClassName}>
        {options.map((opt) => (
          <SelectItem key={opt.value} value={opt.value} disabled={opt.disabled}>
            {opt.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

import type { ReactNode } from "react";
import { Checkbox, cn } from "@/index";

export interface CheckboxFieldProps {
  label: ReactNode;
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  className?: string;
}

export function CheckboxField({
  label,
  checked,
  onCheckedChange,
  disabled,
  className,
}: CheckboxFieldProps) {
  return (
    <label className={cn("flex cursor-pointer items-center gap-2 text-xs", className)}>
      <Checkbox
        checked={checked}
        disabled={disabled}
        onCheckedChange={(value) => onCheckedChange(Boolean(value))}
      />
      <span>{label}</span>
    </label>
  );
}

export interface CheckboxGroupOption {
  id: string;
  label: ReactNode;
}

export interface CheckboxGroupProps {
  options: CheckboxGroupOption[];
  selected: string[];
  onToggle: (id: string, checked: boolean) => void;
  className?: string;
  itemClassName?: string;
}

export function CheckboxGroup({
  options,
  selected,
  onToggle,
  className,
  itemClassName,
}: CheckboxGroupProps) {
  return (
    <div className={cn("flex flex-wrap gap-2", className)}>
      {options.map((opt) => {
        const checked = selected.includes(opt.id);
        return (
          <CheckboxField
            key={opt.id}
            label={opt.label}
            checked={checked}
            onCheckedChange={(next) => onToggle(opt.id, next)}
            className={cn(
              "rounded border border-border bg-background px-2 py-1 text-xs",
              itemClassName
            )}
          />
        );
      })}
    </div>
  );
}

import type { ReactNode } from "react";
import { Switch } from "@/index";
import { cn } from "@/lib/utils";

interface SwitchFieldProps {
  title: string;
  description?: ReactNode;
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  actions?: ReactNode;
  className?: string;
}

export function SwitchField({
  title,
  description,
  checked,
  onCheckedChange,
  disabled,
  actions,
  className,
}: SwitchFieldProps) {
  return (
    <div
      className={cn(
        "flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border p-3",
        className
      )}
    >
      <div className="min-w-0 flex-1">
        <div className="text-sm font-medium">{title}</div>
        {description && <div className="text-xs text-muted-foreground">{description}</div>}
      </div>
      <div className="flex shrink-0 items-center gap-3">
        {actions}
        <Switch
          checked={checked}
          disabled={disabled}
          onCheckedChange={(v) => onCheckedChange(Boolean(v))}
        />
      </div>
    </div>
  );
}

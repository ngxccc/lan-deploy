import { useMemo } from "react";
import { Checkbox, Label } from "@/index";
import { groupBuiltinTasks } from "@/lib/api";
import type { BuiltinTaskSpec } from "@/types/api";

interface BuiltinTaskPickerProps {
  label?: string;
  tasks: BuiltinTaskSpec[];
  selected: string[];
  onToggle: (id: string) => void;
}

export function BuiltinTaskPicker({
  label,
  tasks,
  selected,
  onToggle,
}: BuiltinTaskPickerProps) {
  const grouped = useMemo(() => groupBuiltinTasks(tasks), [tasks]);

  return (
    <div className="space-y-2">
      {label && <Label>{label}</Label>}
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
        {grouped.map((grp) => (
          <div key={grp.key} className="space-y-2 rounded-lg border border-border p-3">
            <div className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
              {grp.label}
            </div>
            <div className="space-y-1.5">
              {grp.items.map((t) => (
                <label
                  key={t.id}
                  title={t.description || t.title}
                  className="flex cursor-pointer items-start gap-2 text-xs"
                >
                  <Checkbox
                    checked={selected.includes(t.id)}
                    onCheckedChange={() => onToggle(t.id)}
                    className="mt-0.5"
                  />
                  <span>{t.title}</span>
                </label>
              ))}
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}

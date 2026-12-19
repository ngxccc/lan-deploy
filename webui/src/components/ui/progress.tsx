"use client";

import { Progress as ProgressPrimitive } from "@base-ui/react/progress";
import { cn } from "../../lib/utils";
import type { ProgressProps, ProgressTone } from "./progress.types";

const TONE_CLASSES: Record<ProgressTone, string> = {
  default: "bg-foreground",
  positive: "bg-status-positive",
  warning: "bg-status-warning",
  danger: "bg-status-danger",
};

export function Progress({
  value,
  tone = "default",
  className,
  ...props
}: ProgressProps) {
  const clamped = Number.isFinite(value) ? Math.max(0, Math.min(100, value)) : 0;

  return (
    <ProgressPrimitive.Root
      data-slot="progress"
      value={Math.round(clamped)}
      min={0}
      max={100}
      className={cn("w-full", className)}
      {...props}
    >
      <ProgressPrimitive.Track
        data-slot="progress-track"
        className="relative h-1.5 w-full overflow-hidden rounded-full bg-muted"
      >
        <ProgressPrimitive.Indicator
          data-slot="progress-indicator"
          className={cn("h-full transition-[width] duration-200", TONE_CLASSES[tone])}
        />
      </ProgressPrimitive.Track>
    </ProgressPrimitive.Root>
  );
}

export type { ProgressProps, ProgressTone } from "./progress.types";

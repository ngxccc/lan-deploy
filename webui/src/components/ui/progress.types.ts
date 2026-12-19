import type * as React from "react";

export type ProgressTone = "default" | "positive" | "warning" | "danger";

export interface ProgressProps extends React.ComponentProps<"div"> {
  value: number;
  tone?: ProgressTone;
}

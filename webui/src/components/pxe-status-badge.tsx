import { Badge, cn } from "@/index";

export interface PxeStatusBadgeProps {
  pxeState?: string;
  pxeActive?: boolean;
  mode?: "label" | "sidebar" | "state";
  title?: string;
  className?: string;
}

export function PxeStatusBadge({
  pxeState,
  pxeActive,
  mode = "label",
  title,
  className,
}: PxeStatusBadgeProps) {
  const isError = pxeState === "error";
  const active = Boolean(pxeActive) || pxeState === "active" || pxeState === "running";
  const variant = isError ? "destructive" : active ? "default" : "secondary";

  if (mode === "sidebar") {
    return (
      <Badge
        variant={variant}
        className={cn(
          "shrink-0 text-[10px] group-data-[collapsible=icon]/sidebar:px-1",
          className
        )}
        title={title}
      >
        <span className="group-data-[collapsible=icon]/sidebar:hidden">
          {pxeState ? `PXE ${pxeState.toUpperCase()}` : active ? "PXE ON" : "PXE OFF"}
        </span>
        <span className="hidden group-data-[collapsible=icon]/sidebar:inline">
          {isError ? "ERR" : active ? "ON" : "OFF"}
        </span>
      </Badge>
    );
  }

  const text =
    mode === "state"
      ? `PXE: ${pxeState || (active ? "running" : "standby")}`
      : isError
        ? "Lỗi PXE"
        : pxeState === "disabled"
          ? "Đang tắt"
          : active
            ? "Đang chạy"
            : "Tạm dừng";

  return (
    <Badge variant={variant} title={title} className={className}>
      {text}
    </Badge>
  );
}

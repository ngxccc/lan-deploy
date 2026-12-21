import type { ReactNode } from "react";
import { CardDescription, CardHeader, CardTitle, cn } from "@/index";

export interface SectionCardHeaderProps {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  className?: string;
  titleClassName?: string;
}

export function SectionCardHeader({
  title,
  description,
  actions,
  className,
  titleClassName,
}: SectionCardHeaderProps) {
  return (
    <CardHeader
      className={cn(
        "flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between",
        className
      )}
    >
      <div>
        <CardTitle className={cn("text-base", titleClassName)}>{title}</CardTitle>
        {description ? <CardDescription>{description}</CardDescription> : null}
      </div>
      {actions ? (
        <div className="flex flex-wrap items-center gap-2">{actions}</div>
      ) : null}
    </CardHeader>
  );
}

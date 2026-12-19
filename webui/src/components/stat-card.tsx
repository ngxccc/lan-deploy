import type { ReactNode } from "react";
import { Card, CardContent, CardDescription, CardHeader } from "@/index";
import { cn } from "@/lib/utils";

interface StatCardProps {
  label: string;
  icon?: ReactNode;
  value: ReactNode;
  footer?: ReactNode;
  className?: string;
}

export function StatCard({ label, icon, value, footer, className }: StatCardProps) {
  return (
    <Card className={className}>
      <CardHeader className="flex flex-row items-center justify-between pb-2">
        <CardDescription>{label}</CardDescription>
        {icon && <span className="text-muted-foreground">{icon}</span>}
      </CardHeader>
      <CardContent>
        <div className="text-2xl font-bold tabular-nums">{value}</div>
        {footer && <div className="mt-1 text-xs text-muted-foreground">{footer}</div>}
      </CardContent>
    </Card>
  );
}

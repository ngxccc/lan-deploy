import { useEffect, useMemo, useRef, useState } from "react";
import { RefreshCw, Trash2 } from "lucide-react";
import { Button, Card, CardContent, Input, Switch } from "@/index";
import { SectionCardHeader } from "@/components/section-card-header";
import { SelectField } from "@/components/select-field";
import type { ConsoleLogEntry } from "@/types/api";

interface ConsoleLogsTabProps {
  consoleLogs: ConsoleLogEntry[];
  active: boolean;
  onRefreshConsole: () => void;
  onClearConsole: () => void;
}

const LOG_LEVEL_OPTIONS = [
  { value: "all", label: "Tất cả mức độ" },
  { value: "info", label: "Info" },
  { value: "ok", label: "Thành công" },
  { value: "warn", label: "Cảnh báo" },
  { value: "err", label: "Lỗi" },
];

export function ConsoleLogsTab({
  consoleLogs,
  active,
  onRefreshConsole,
  onClearConsole,
}: ConsoleLogsTabProps) {
  const [logSearch, setLogSearch] = useState("");
  const [logLevel, setLogLevel] = useState("all");
  const [autoScroll, setAutoScroll] = useState(true);
  const logEndRef = useRef<HTMLDivElement>(null);

  const filteredLogs = useMemo(() => {
    const q = logSearch.trim().toLowerCase();
    return consoleLogs.filter((entry) => {
      if (logLevel !== "all" && entry.level.toLowerCase() !== logLevel) return false;
      if (q && !entry.message.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [consoleLogs, logSearch, logLevel]);

  useEffect(() => {
    if (autoScroll && active) {
      logEndRef.current?.scrollIntoView({ behavior: "smooth" });
    }
  }, [filteredLogs.length, autoScroll, active]);

  return (
    <Card>
      <SectionCardHeader
        title="Console Server, nhật ký hệ thống"
        description="Theo dõi trực tiếp log DHCP/PXE, Auth PIN, SMB, Multicast và WinAgent theo thời gian thực."
        actions={
          <>
            <Button variant="outline" size="sm" onClick={onRefreshConsole}>
              <RefreshCw className="mr-1.5 size-3.5" />
              Tải lại
            </Button>
            <Button variant="outline" size="sm" onClick={onClearConsole}>
              <Trash2 className="mr-1.5 size-3.5" />
              Xóa màn hình
            </Button>
          </>
        }
      />
      <CardContent className="space-y-3">
        <div className="flex flex-wrap items-center gap-2">
          <Input
            placeholder="Lọc theo từ khóa (IP, MAC, Auth, UWF, PXE)..."
            value={logSearch}
            onChange={(e) => setLogSearch(e.target.value)}
            className="max-w-sm"
          />
          <SelectField
            value={logLevel}
            onValueChange={setLogLevel}
            options={LOG_LEVEL_OPTIONS}
            triggerClassName="w-[160px]"
          />
          <label className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
            <Switch checked={autoScroll} onCheckedChange={(v) => setAutoScroll(Boolean(v))} />
            Tự cuộn xuống cuối
          </label>
        </div>

        <div className="h-[460px] overflow-y-auto rounded-lg border border-border bg-black/90 p-3 font-mono text-xs text-zinc-200">
          {filteredLogs.length === 0 ? (
            <div className="py-8 text-center text-zinc-500">
              Chưa có dòng nhật ký nào khớp bộ lọc.
            </div>
          ) : (
            filteredLogs.map((entry) => (
              <div
                key={entry.seq}
                className={`whitespace-pre-wrap break-all py-0.5 leading-relaxed ${
                  entry.level === "err" || entry.level === "error"
                    ? "text-[var(--status-danger)]"
                    : entry.level === "warn"
                      ? "text-[var(--status-warning)]"
                      : entry.level === "ok"
                        ? "text-[var(--status-positive)]"
                        : "text-zinc-200"
                }`}
              >
                <span className="mr-2 text-zinc-500">{entry.timestamp}</span>
                {entry.message}
              </div>
            ))
          )}
          <div ref={logEndRef} />
        </div>
      </CardContent>
    </Card>
  );
}

import { FileText, Flame, Play, Snowflake, Trash2 } from "lucide-react";
import {
  Badge,
  Button,
  Card,
  CardContent,
  Checkbox,
  Progress,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/index";
import { EmptyState } from "@/components/empty-state";
import { SectionCardHeader } from "@/components/section-card-header";
import { getUWFBadge } from "@/lib/api";
import type { WinAgentAction } from "@/lib/server-client";
import type { WinAgentStatus } from "@/types/api";

interface OnlineAgentsCardProps {
  agents: WinAgentStatus[];
  onlineAgentIDs: string[];
  effectiveSelected: string[];
  dispatching: boolean;
  onToggleAgent: (id: string) => void;
  onToggleAllOnline: () => void;
  onDispatchAction: (agentIDs: string[], action: WinAgentAction) => void;
  onOpenAgentLog: (id: string, name: string) => void;
}

export function OnlineAgentsCard({
  agents,
  onlineAgentIDs,
  effectiveSelected,
  dispatching,
  onToggleAgent,
  onToggleAllOnline,
  onDispatchAction,
  onOpenAgentLog,
}: OnlineAgentsCardProps) {
  return (
    <Card>
      <SectionCardHeader
        title="Danh sách máy Windows đang kết nối"
        description="Chọn 1 hoặc nhiều máy để đẩy phần mềm/tiện ích chạy ngay, hoặc bật/tắt đóng băng ổ C: (UWF) 1-click."
        actions={
          <>
            <Button
              size="sm"
              disabled={dispatching || effectiveSelected.length === 0}
              onClick={() => onDispatchAction(effectiveSelected, "run_manifest")}
            >
              <Play className="mr-1.5 size-3.5" />
              Đẩy tác vụ ({effectiveSelected.length})
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={dispatching || effectiveSelected.length === 0}
              onClick={() => onDispatchAction(effectiveSelected, "uwf_freeze")}
            >
              <Snowflake className="mr-1.5 size-3.5" />
              Bật đóng băng (UWF)
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={dispatching || effectiveSelected.length === 0}
              onClick={() => onDispatchAction(effectiveSelected, "uwf_unfreeze")}
            >
              <Flame className="mr-1.5 size-3.5" />
              Mở băng (UWF)
            </Button>
            <Button
              size="sm"
              variant="destructive"
              disabled={dispatching || effectiveSelected.length === 0}
              onClick={() => onDispatchAction(effectiveSelected, "uninstall")}
            >
              <Trash2 className="mr-1.5 size-3.5" />
              Gỡ Agent
            </Button>
          </>
        }
      />
      <CardContent>
        {agents.length === 0 ? (
          <EmptyState>
            Chưa có máy Windows nào kết nối. Chuyển sang tab <strong>Bộ cài Agent</strong> để tải
            file <code>lan-deploy-install-agent.cmd</code> chạy trên máy trạm.
          </EmptyState>
        ) : (
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="w-10 pr-2">
                  <Checkbox
                    checked={
                      onlineAgentIDs.length > 0 &&
                      effectiveSelected.length === onlineAgentIDs.length
                    }
                    onCheckedChange={onToggleAllOnline}
                  />
                </TableHead>
                <TableHead>Máy tính / IP</TableHead>
                <TableHead>Hệ điều hành, UWF</TableHead>
                <TableHead>Trạng thái</TableHead>
                <TableHead className="pr-0 text-right">Thao tác</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {agents.map((a) => {
                const reg = a.registration || ({} as typeof a.registration);
                const uwf = getUWFBadge(reg.uwf_state);
                const checked = effectiveSelected.includes(a.id);
                return (
                  <TableRow key={a.id}>
                    <TableCell className="pr-2">
                      <Checkbox checked={checked} onCheckedChange={() => onToggleAgent(a.id)} />
                    </TableCell>
                    <TableCell>
                      <div className="font-medium">{a.display_name || reg.hostname || a.id}</div>
                      <div className="font-mono text-xs text-muted-foreground">
                        {reg.ip || "--"} · v{reg.agent_version || "?"}
                      </div>
                    </TableCell>
                    <TableCell>
                      <div className="text-xs">{reg.os_version || "--"}</div>
                      <div className="mt-1">
                        <Badge
                          variant={
                            uwf.tone === "danger"
                              ? "destructive"
                              : uwf.tone === "positive"
                                ? "default"
                                : "secondary"
                          }
                          className="text-[11px]"
                        >
                          {uwf.label}
                        </Badge>
                      </div>
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <Badge
                          variant={
                            a.state === "busy"
                              ? "default"
                              : a.last_error
                                ? "destructive"
                                : "outline"
                          }
                        >
                          {a.state === "busy"
                            ? "Đang chạy"
                            : a.state === "online"
                              ? "Sẵn sàng"
                              : a.state === "uninstalling"
                                ? "Đang gỡ"
                                : "Offline"}
                        </Badge>
                      </div>
                      {a.current_step && (
                        <div className="mt-1 max-w-lg break-words whitespace-pre-wrap text-xs text-muted-foreground">
                          {a.current_step}
                        </div>
                      )}
                      {a.state === "busy" && (
                        <Progress
                          value={Math.round(a.progress_percent || 0)}
                          className="mt-1.5 h-1.5 w-40"
                        />
                      )}
                      {a.last_error && (
                        <div
                          title={a.last_error}
                          className="mt-1 max-w-md break-words text-xs text-destructive"
                        >
                          {a.last_error}
                        </div>
                      )}
                    </TableCell>
                    <TableCell className="pr-0 text-right">
                      <div className="inline-flex items-center gap-1.5">
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={!a.has_log}
                          onClick={() =>
                            onOpenAgentLog(a.id, a.display_name || reg.hostname || a.id)
                          }
                        >
                          <FileText className="mr-1 size-3.5" />
                          Log
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() => onDispatchAction([a.id], "uninstall")}
                        >
                          Gỡ
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}

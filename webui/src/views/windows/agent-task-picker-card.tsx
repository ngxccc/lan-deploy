import { useState } from "react";
import { FolderDown, Import, Play, Terminal } from "lucide-react";
import {
  Button,
  Card,
  CardContent,
  Checkbox,
  Input,
  Label,
  Separator,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Textarea,
} from "@/index";
import { BuiltinTaskPicker } from "@/components/builtin-task-picker";
import { SectionCardHeader } from "@/components/section-card-header";
import { SelectField } from "@/components/select-field";
import { SwitchField } from "@/components/switch-field";
import { WingetAppPicker } from "@/components/winget-app-picker";
import type { PostInstallCatalog } from "@/types/api";

const SHELL_OPTIONS = [
  { value: "powershell", label: "PowerShell (.ps1)" },
  { value: "cmd", label: "Command Prompt (.cmd)" },
];

const COLLECT_PRESETS = [
  { label: "Desktop tất cả user", path: "C:\\Users\\*\\Desktop\\*" },
  { label: "Documents tất cả user", path: "C:\\Users\\*\\Documents\\*" },
  { label: "Log Windows Panther", path: "C:\\Windows\\Panther\\*.log" },
  { label: "Log LanDeploy", path: "C:\\ProgramData\\LanDeploy\\*.log" },
];

export interface AgentTaskPickerState {
  selWinget: string[];
  customWinget: string;
  selScripts: string[];
  includeOffice365: boolean;
  selUtilities: string[];
  onlineDrivers: boolean;
  driverPack: string;
  lanFix: boolean;
}

interface AgentTaskPickerCardProps {
  catalog?: PostInstallCatalog;
  state: AgentTaskPickerState;
  selectedCount: number;
  dispatching: boolean;
  onPatchState: (patch: Partial<AgentTaskPickerState>) => void;
  onLoadFromTemplate: () => void;
  onRunInlineScript: (shell: "powershell" | "cmd", content: string) => void;
  onCollectFiles: (pathsRaw: string, label: string, maxMB: string) => void;
  onNavigateUploads: () => void;
}

export function AgentTaskPickerCard({
  catalog,
  state,
  selectedCount,
  dispatching,
  onPatchState,
  onLoadFromTemplate,
  onRunInlineScript,
  onCollectFiles,
  onNavigateUploads,
}: AgentTaskPickerCardProps) {
  const [pickerTab, setPickerTab] = useState("apps");
  const [inlineShell, setInlineShell] = useState<"powershell" | "cmd">("powershell");
  const [inlineScript, setInlineScript] = useState("");
  const [collectPaths, setCollectPaths] = useState("");
  const [collectLabel, setCollectLabel] = useState("");
  const [collectMaxMB, setCollectMaxMB] = useState("256");

  function toggleListItem(key: "selWinget" | "selScripts" | "selUtilities", value: string) {
    const list = state[key];
    onPatchState({
      [key]: list.includes(value) ? list.filter((x) => x !== value) : [...list, value],
    });
  }

  const driverOptions = [
    { value: "__none__", label: "-- Không dùng gói offline --" },
    ...(catalog?.drivers ?? []).map((d) => ({ value: d.name, label: d.name })),
  ];

  return (
    <Card>
      <SectionCardHeader
        title="Bộ chọn tác vụ chạy ngay (One-off — không làm thay đổi cấu hình PXE)"
        description="Tích chọn các mục cần đẩy ngay xuống các máy Windows Online đã chọn ở bảng trên."
        actions={
          <Button variant="outline" size="sm" onClick={onLoadFromTemplate}>
            <Import className="mr-1.5 size-3.5" />
            Nạp từ mẫu Post-Install
          </Button>
        }
      />
      <CardContent>
        <Tabs value={pickerTab} onValueChange={setPickerTab} className="space-y-4">
          <TabsList>
            <TabsTrigger value="apps">
              Ứng dụng, Office, Scripts (
              {state.selWinget.length + state.selScripts.length + (state.includeOffice365 ? 1 : 0)})
            </TabsTrigger>
            <TabsTrigger value="utilities">
              Tiện ích Windows ({state.selUtilities.length})
            </TabsTrigger>
            <TabsTrigger value="drivers">
              Drivers, Sửa mạng LAN (
              {(state.onlineDrivers ? 1 : 0) + (state.driverPack ? 1 : 0) + (state.lanFix ? 1 : 0)}
              )
            </TabsTrigger>
            <TabsTrigger value="script">
              <Terminal className="mr-1.5 size-3.5" />
              Chạy Script nhanh
            </TabsTrigger>
            <TabsTrigger value="collect">
              <FolderDown className="mr-1.5 size-3.5" />
              Thu file từ máy
            </TabsTrigger>
          </TabsList>

          <TabsContent value="apps" className="space-y-4">
            <WingetAppPicker
              label="Ứng dụng cài nhanh (Winget-Lite Direct HTTPS)"
              presets={catalog?.winget_presets ?? []}
              selected={state.selWinget}
              onToggle={(id) => toggleListItem("selWinget", id)}
              customValue={state.customWinget}
              onCustomChange={(v) => onPatchState({ customWinget: v })}
              customPlaceholder="Thêm Winget Package ID khác (cách nhau dấu phẩy, VD: Git.Git, Python.Python.3.12)"
            />

            <Separator />

            <SwitchField
              title="Cài đặt Microsoft Office 365 / Office Suite (LAN ODT)"
              description="Dùng bộ cài đã tải sẵn ở phần cấu hình Office 365 trên Server."
              checked={state.includeOffice365}
              onCheckedChange={(v) => onPatchState({ includeOffice365: v })}
            />

            {(catalog?.scripts?.length || 0) > 0 && (
              <>
                <Separator />
                <div className="space-y-2">
                  <Label>Scripts tùy chỉnh trong custom/postinstall/scripts/</Label>
                  <div className="flex flex-wrap gap-x-4 gap-y-1">
                    {(catalog?.scripts ?? []).map((s) => (
                      <label
                        key={s.name}
                        className={`flex cursor-pointer items-center gap-2 px-2 py-1 font-mono text-xs transition-colors hover:bg-muted/50 ${state.selScripts.includes(s.name) ? "bg-muted/40 text-foreground" : ""}`}
                      >
                        <Checkbox
                          checked={state.selScripts.includes(s.name)}
                          onCheckedChange={() => toggleListItem("selScripts", s.name)}
                        />
                        {s.name}
                      </label>
                    ))}
                  </div>
                </div>
              </>
            )}
          </TabsContent>

          <TabsContent value="utilities" className="space-y-4">
            <BuiltinTaskPicker
              tasks={catalog?.builtin_tasks ?? []}
              selected={state.selUtilities}
              onToggle={(id) => toggleListItem("selUtilities", id)}
            />
          </TabsContent>

          <TabsContent value="drivers" className="space-y-3">
            <SwitchField
              title="Tự động cài Driver thiếu qua Windows Update Online"
              description="Quét thiết bị thiếu driver và cài trực tiếp từ Microsoft Update Catalog."
              checked={state.onlineDrivers}
              onCheckedChange={(v) => onPatchState({ onlineDrivers: v })}
            />

            {(catalog?.drivers?.length || 0) > 0 && (
              <>
                <Separator />
                <div className="space-y-1.5">
                  <Label htmlFor="wa-driver-pack">
                    Hoặc chọn gói Driver Offline (custom/postinstall/drivers/)
                  </Label>
                  <SelectField
                    id="wa-driver-pack"
                    value={state.driverPack || "__none__"}
                    onValueChange={(v) => onPatchState({ driverPack: v === "__none__" ? "" : v })}
                    options={driverOptions}
                    triggerClassName="max-w-md"
                  />
                </div>
              </>
            )}

            <Separator />

            <SwitchField
              title="Tự sửa mạng LAN, Firewall (Public → Private, mở Ping, SMB 445)"
              description="Khắc phục tình trạng máy trạm bị Windows Firewall chặn Ping/SMB trong phòng máy."
              checked={state.lanFix}
              onCheckedChange={(v) => onPatchState({ lanFix: v })}
            />
          </TabsContent>

          <TabsContent value="script" className="space-y-3">
            <div className="flex flex-col gap-2 sm:flex-row sm:items-end sm:justify-between">
              <div className="space-y-1.5">
                <Label htmlFor="wa-inline-shell">Trình thực thi (chạy dưới quyền SYSTEM)</Label>
                <SelectField
                  id="wa-inline-shell"
                  value={inlineShell}
                  onValueChange={(v) => setInlineShell(v === "cmd" ? "cmd" : "powershell")}
                  options={SHELL_OPTIONS}
                  triggerClassName="w-56"
                />
              </div>
              <Button
                size="sm"
                disabled={dispatching || selectedCount === 0 || !inlineScript.trim()}
                onClick={() => onRunInlineScript(inlineShell, inlineScript)}
              >
                <Play className="mr-1.5 size-3.5" />
                Chạy Script trên {selectedCount} máy đã chọn
              </Button>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="wa-inline-script">Nội dung Script (tối đa 64 KiB)</Label>
              <Textarea
                id="wa-inline-script"
                rows={8}
                className="font-mono text-xs"
                placeholder={
                  inlineShell === "cmd"
                    ? "@echo off\nipconfig /all"
                    : "whoami\nGet-PSDrive C"
                }
                value={inlineScript}
                onChange={(e) => setInlineScript(e.target.value)}
              />
              <p className="text-xs text-muted-foreground">
                Toàn bộ stdout/stderr sẽ tự động gửi về Server sau khi chạy xong — bấm{" "}
                <strong>Xem log</strong> ở bảng máy phía trên để đọc kết quả.
              </p>
            </div>
          </TabsContent>

          <TabsContent value="collect" className="space-y-3">
            <div className="flex flex-col gap-2 sm:flex-row sm:items-end sm:justify-between">
              <div className="grid flex-1 grid-cols-1 gap-2 sm:grid-cols-2">
                <div className="space-y-1.5">
                  <Label htmlFor="wa-collect-label">Nhãn / Ca thi / Môn học (tuỳ chọn)</Label>
                  <Input
                    id="wa-collect-label"
                    placeholder="VD: CaThi-1, KiemTra-15p"
                    value={collectLabel}
                    onChange={(e) => setCollectLabel(e.target.value)}
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="wa-collect-maxmb">Giới hạn dung lượng mỗi máy (MB)</Label>
                  <Input
                    id="wa-collect-maxmb"
                    type="number"
                    min={1}
                    max={2048}
                    value={collectMaxMB}
                    onChange={(e) => setCollectMaxMB(e.target.value)}
                  />
                </div>
              </div>
              <Button
                size="sm"
                disabled={dispatching || selectedCount === 0 || !collectPaths.trim()}
                onClick={() => onCollectFiles(collectPaths, collectLabel, collectMaxMB)}
              >
                <FolderDown className="mr-1.5 size-3.5" />
                Thu file từ {selectedCount} máy đã chọn
              </Button>
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-xs text-muted-foreground">Mẫu nhanh:</span>
              {COLLECT_PRESETS.map((preset) => (
                <Button
                  key={preset.label}
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 px-2 text-xs"
                  onClick={() =>
                    setCollectPaths((prev) =>
                      prev.trim() ? `${prev.trim()}\n${preset.path}` : preset.path
                    )
                  }
                >
                  + {preset.label}
                </Button>
              ))}
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="wa-collect-paths">
                Đường dẫn file, thư mục hoặc wildcard (mỗi dòng 1 đường dẫn)
              </Label>
              <Textarea
                id="wa-collect-paths"
                rows={5}
                className="font-mono text-xs"
                placeholder={"C:\\Users\\*\\Desktop\\BaiThi\\*\nC:\\Logs\\*.log"}
                value={collectPaths}
                onChange={(e) => setCollectPaths(e.target.value)}
              />
              <p className="text-xs text-muted-foreground">
                Nếu khớp nhiều file hoặc thư mục, Agent sẽ tự nén thành 1 tệp <code>.zip</code> rồi
                đẩy về Server. Mở tab{" "}
                <button
                  type="button"
                  className="underline hover:text-foreground"
                  onClick={onNavigateUploads}
                >
                  File đã nhận
                </button>{" "}
                để xem và tải về.
              </p>
            </div>
          </TabsContent>
        </Tabs>
      </CardContent>
    </Card>
  );
}

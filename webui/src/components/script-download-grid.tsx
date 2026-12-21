import type { ReactNode } from "react";
import { Download, FileSpreadsheet, ShieldCheck, Wrench } from "lucide-react";
import { buttonVariants, Card, CardContent, CardDescription, CardHeader, CardTitle, cn } from "@/index";
import type { WinAgentServerInfo } from "@/types/api";

interface BootstrapScriptItem {
  href: string;
  filename: string;
  shortLabel: string;
  title: string;
  description: ReactNode;
  primary?: boolean;
  icon: "shield" | "wrench" | "download" | "office";
}

const BOOTSTRAP_SCRIPTS: BootstrapScriptItem[] = [
  {
    href: "/win/install-agent.cmd",
    filename: "lan-deploy-install-agent.cmd",
    shortLabel: "Cài Agent + Tự sửa LAN (.cmd)",
    title: "Cài Agent + Tự sửa LAN (Khuyên dùng)",
    description:
      "Chạy 1 lần với quyền Administrator: tự động chuyển mạng Public → Private, mở Ping, SMB 445, tải và cài LAN Deploy Windows Service.",
    primary: true,
    icon: "shield",
  },
  {
    href: "/lan/fix.cmd",
    filename: "lan-deploy-fix-lan.cmd",
    shortLabel: "Sửa mạng LAN / Firewall (.cmd)",
    title: "Chỉ sửa mạng LAN, Firewall",
    description:
      "Chẩn đoán 4 bước trước/sau khi sửa, xuất báo cáo chi tiết ra file text mà không cài thêm Service.",
    icon: "wrench",
  },
  {
    href: "/win/run.cmd",
    filename: "lan-deploy-run.cmd",
    shortLabel: "Chạy Post-Install 1 lần (.cmd)",
    title: "Chạy Post-Install 1 lần (One-shot)",
    description:
      "Tải và chạy ngay các tác vụ Post-Install đã cấu hình trên Server mà không cài Service chạy nền.",
    icon: "download",
  },
  {
    href: "/win/uninstall-agent.cmd",
    filename: "lan-deploy-uninstall-agent.cmd",
    shortLabel: "Gỡ cài đặt Agent (.cmd)",
    title: "Gỡ cài đặt Agent",
    description: (
      <>
        Dừng Windows Service, gỡ sạch <code>LanDeployAgent</code> và xóa thư mục{" "}
        <code>C:\ProgramData\LanDeploy</code>.
      </>
    ),
    icon: "download",
  },
];

const OFFICE365_SCRIPT: BootstrapScriptItem = {
  href: "/office365/install.cmd",
  filename: "install-office365.cmd",
  shortLabel: "Cài Office 365 qua LAN (.cmd)",
  title: "Cài Microsoft Office 365 qua LAN (Không cần Agent)",
  description:
    "Chạy 1 lần với quyền Administrator trên máy Windows đã cài sẵn. Tự động ưu tiên SMB share trên Server, nếu không truy cập được sẽ tự chuyển sang tải qua HTTP LAN.",
  icon: "office",
};

function renderIcon(icon: BootstrapScriptItem["icon"]) {
  if (icon === "shield") return <ShieldCheck className="size-4" />;
  if (icon === "wrench") return <Wrench className="size-4" />;
  if (icon === "office") return <FileSpreadsheet className="size-4" />;
  return <Download className="size-4" />;
}

interface ScriptDownloadGridProps {
  variant?: "compact" | "cards";
  winAgentInfo?: WinAgentServerInfo;
  lanFixURL?: string;
  office365Ready?: boolean;
}

export function ScriptDownloadGrid({
  variant = "cards",
  winAgentInfo,
  lanFixURL,
  office365Ready = false,
}: ScriptDownloadGridProps) {
  const baseScripts = office365Ready ? [OFFICE365_SCRIPT, ...BOOTSTRAP_SCRIPTS] : BOOTSTRAP_SCRIPTS;
  const scripts = baseScripts.map((item) => {
    if (item.href === "/win/install-agent.cmd" && winAgentInfo?.install_agent_cmd_url) {
      return { ...item, href: winAgentInfo.install_agent_cmd_url };
    }
    if (item.href === "/lan/fix.cmd" && lanFixURL) {
      return { ...item, href: lanFixURL };
    }
    if (item.href === "/win/run.cmd" && winAgentInfo?.oneshot_cmd_url) {
      return { ...item, href: winAgentInfo.oneshot_cmd_url };
    }
    if (item.href === "/win/uninstall-agent.cmd" && winAgentInfo?.uninstall_agent_cmd_url) {
      return { ...item, href: winAgentInfo.uninstall_agent_cmd_url };
    }
    return item;
  });

  if (variant === "compact") {
    return (
      <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
        {scripts.map((item) => (
          <a
            key={item.href}
            href={item.href}
            download
            className={cn(
              buttonVariants({ variant: item.primary ? "default" : "outline", size: "lg" }),
              "gap-2"
            )}
          >
            {renderIcon(item.icon)}
            {item.shortLabel}
          </a>
        ))}
      </div>
    );
  }

  return (
    <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
      {scripts.map((item) => (
        <Card key={item.href}>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              {item.icon !== "download" && renderIcon(item.icon)}
              {item.title}
            </CardTitle>
            <CardDescription>{item.description}</CardDescription>
          </CardHeader>
          <CardContent>
            <a
              href={item.href}
              download
              className={cn(
                buttonVariants({ variant: item.primary ? "default" : "outline" }),
                "gap-2"
              )}
            >
              <Download className="size-4" />
              Tải {item.filename}
            </a>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}

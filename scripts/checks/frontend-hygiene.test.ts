import { describe, expect, it } from "bun:test";
import {
  evaluateIconButtonAccessibility,
  evaluateNoDeadSseSnapshotListener,
  evaluateNoUntypedApiRecords,
  evaluateNoUnusedComponentProps,
} from "./frontend-hygiene.ts";

describe("frontend hygiene guardrails", () => {
  it("rejects Record<string, unknown> in api.ts and accepts typed interfaces", () => {
    const bad = "export interface NetworkHealthSnapshot { server: Record<string, unknown>; }\n";
    const hits = evaluateNoUntypedApiRecords("webui/src/types/api.ts", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("webui-no-untyped-api-record");

    const good = "export interface NetworkHealthSnapshot { server: ServerNetworkInfo; }\n";
    expect(evaluateNoUntypedApiRecords("webui/src/types/api.ts", good)).toEqual([]);
  });

  it("rejects dead SSE snapshot listeners and accepts console/message handlers", () => {
    const bad = 'es.addEventListener("snapshot", onSnap);\n';
    const hits = evaluateNoDeadSseSnapshotListener("webui/src/app.tsx", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("webui-no-dead-sse-snapshot");

    const good = 'es.addEventListener("console", onConsole);\nes.onmessage = onSnap;\n';
    expect(evaluateNoDeadSseSnapshotListener("webui/src/app.tsx", good)).toEqual([]);
  });

  it("requires aria-label, title, or sr-only text on icon-only Buttons", () => {
    const bad = `
export function Demo() {
  return (
    <Button size="icon-sm" variant="ghost" onClick={() => remove(0)}>
      <Trash2 className="size-3.5" />
    </Button>
  );
}
`;
    const hits = evaluateIconButtonAccessibility("webui/src/views/pxe/demo.tsx", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("webui-icon-button-a11y");

    const good = `
export function Demo() {
  return (
    <>
      <Button size="icon-sm" variant="ghost" aria-label="Xóa phân vùng" onClick={() => remove(0)}>
        <Trash2 className="size-3.5" />
      </Button>
      <Button size="icon" variant="ghost" onClick={() => toggle((d) => !d)} title="Đổi giao diện">
        <Sun className="size-4" />
      </Button>
    </>
  );
}
`;
    expect(evaluateIconButtonAccessibility("webui/src/views/pxe/demo.tsx", good)).toEqual([]);
  });

  it("rejects unused props in *Props interfaces while ignoring callback parameter names", () => {
    const bad = `
interface DemoProps {
  title: string;
  onAddPartition: () => void;
}
export function Demo({ title }: DemoProps) {
  return <div>{title}</div>;
}
`;
    const hits = evaluateNoUnusedComponentProps("webui/src/views/pxe/demo.tsx", bad);
    expect(hits).toHaveLength(1);
    expect(hits[0]?.rule).toBe("webui-no-unused-props");
    expect(hits[0]?.message).toContain("onAddPartition");

    const good = `
interface DemoProps {
  title: string;
  onAction: (endpoint: string, opts?: { force?: boolean }) => void;
}
export function Demo({ title, onAction }: DemoProps) {
  return <button onClick={() => onAction("/api")}>{title}</button>;
}
`;
    expect(evaluateNoUnusedComponentProps("webui/src/views/pxe/demo.tsx", good)).toEqual([]);
  });
});

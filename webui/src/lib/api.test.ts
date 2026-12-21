import { describe, expect, test } from "bun:test";
import {
  formatBytes,
  formatRAM,
  getUWFBadge,
  groupBuiltinTasks,
  ipToNumber,
  naturalCompare,
  suggestStandalonePoolForIP,
} from "./api";

describe("webui/lib/api helpers", () => {
  test("formatBytes and formatRAM format capacities cleanly", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1024 * 1024 * 512)).toBe("512 MB");
    expect(formatRAM(16 * 1024 ** 3)).toBe("16.0 GB");
  });

  test("suggestStandalonePoolForIP derives .50-.200 pool", () => {
    expect(suggestStandalonePoolForIP("192.168.1.182")).toEqual({
      start: "192.168.1.50",
      end: "192.168.1.200",
    });
    expect(suggestStandalonePoolForIP("invalid")).toEqual({ start: "", end: "" });
  });

  test("ipToNumber and naturalCompare sort deterministically", () => {
    expect(ipToNumber("192.168.1.2") < ipToNumber("192.168.1.10")).toBe(true);
    expect(naturalCompare("PC-2", "PC-10") < 0).toBe(true);
  });

  test("getUWFBadge maps known and unknown UWF states", () => {
    expect(getUWFBadge("enabled").tone).toBe("positive");
    expect(getUWFBadge("unsupported").tone).toBe("danger");
    expect(getUWFBadge("pending_enable").tone).toBe("warning");
    expect(getUWFBadge(undefined).tone).toBe("muted");
  });

  test("groupBuiltinTasks groups tasks by category in stable order", () => {
    const groups = groupBuiltinTasks([
      { id: "a", title: "Task A", category: "explorer" },
      { id: "b", title: "Task B", category: "ui_input" },
      { id: "c", title: "Task C", category: "system" },
    ]);
    expect(groups.map((g) => g.key)).toEqual(["system", "explorer", "ui_input"]);
    expect(groups[2]?.label).toBe("Giao diện, Bàn phím, Trải nghiệm");
  });
});

import { describe, expect, test } from "bun:test";
import type { ClientRegistration } from "@/types/api";
import {
  canApproveClient,
  clientLabel,
  countPendingDeployClients,
  formatDiskLabel,
  isClientActive,
  isClientCancellable,
  resolveClientDisk,
} from "./pxe-utils";

describe("pxe-utils", () => {
  test("clientLabel falls back cleanly with optional assigned_hostname", () => {
    expect(clientLabel({ id: "aa:bb", display_name: "May-01", assigned_hostname: "PC-01" })).toBe(
      "May-01"
    );
    expect(clientLabel({ id: "aa:bb", display_name: "", assigned_hostname: "PC-01" }, true)).toBe(
      "PC-01"
    );
    expect(clientLabel({ id: "aa:bb", display_name: "", assigned_hostname: "PC-01" }, false)).toBe(
      "aa:bb"
    );
  });

  test("resolveClientDisk prioritizes selectedDisks, then target_disk, then first hardware disk", () => {
    const registration = {
      disks: [
        {
          path: "/dev/sda",
          size_bytes: 500_000_000_000,
          model: "NVMe",
          transport: "nvme",
          removable: false,
          part_table: "gpt",
        },
      ],
    } as ClientRegistration;
    const client = {
      id: "c1",
      target_disk: "/dev/sdb",
      registration,
    };
    expect(resolveClientDisk(client, { c1: "/dev/nvme0n1" })).toBe("/dev/nvme0n1");
    expect(resolveClientDisk(client, {})).toBe("/dev/sdb");
    expect(resolveClientDisk({ ...client, target_disk: "" }, {})).toBe("/dev/sda");
  });

  test("formatDiskLabel formats removable tag and partition table optionally", () => {
    const disk = {
      path: "/dev/sdb",
      size_bytes: 64 * 1024 ** 3,
      model: "SanDisk",
      transport: "usb",
      removable: true,
      part_table: "gpt",
    };
    expect(formatDiskLabel(disk)).toBe("/dev/sdb · 64.0 GB (SanDisk)");
    expect(formatDiskLabel(disk, { includeRemovableTag: true })).toBe(
      "/dev/sdb · 64.0 GB (SanDisk) [USB]"
    );
    expect(formatDiskLabel(disk, { includePartTable: true })).toBe(
      "/dev/sdb · 64.0 GB (SanDisk) · gpt"
    );
  });

  test("client state predicates and pending deploy count", () => {
    expect(canApproveClient({ state: "pending_approval" })).toBe(true);
    expect(canApproveClient({ state: "failed" })).toBe(true);
    expect(canApproveClient({ state: "rejected" })).toBe(true);
    expect(canApproveClient({ state: "deploying" })).toBe(false);

    expect(isClientActive({ state: "deploying" })).toBe(true);
    expect(isClientActive({ state: "post_install" })).toBe(true);
    expect(isClientActive({ state: "queued" })).toBe(false);

    expect(isClientCancellable({ state: "queued" })).toBe(true);
    expect(isClientCancellable({ state: "deploying" })).toBe(true);
    expect(isClientCancellable({ state: "completed" })).toBe(false);

    expect(
      countPendingDeployClients([
        { state: "pending_approval", registration: { mode: "deploy" } as ClientRegistration },
        { state: "pending_approval", registration: { mode: "capture" } as ClientRegistration },
        { state: "deploying", registration: { mode: "deploy" } as ClientRegistration },
      ])
    ).toBe(1);
  });
});

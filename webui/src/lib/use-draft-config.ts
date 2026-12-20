import { useEffect, useMemo, useState } from "react";
import type { CustomPartitionSpec, DeployConfig } from "@/types/api";

function stableStringify(value: unknown): string {
  if (value === null || value === undefined) return "null";
  if (typeof value !== "object") return JSON.stringify(value);
  if (Array.isArray(value)) {
    return `[${value.map((item) => stableStringify(item)).join(",")}]`;
  }
  const entries = Object.entries(value as Record<string, unknown>)
    .filter(([, v]) => v !== undefined)
    .sort(([a], [b]) => a.localeCompare(b));
  return `{${entries.map(([k, v]) => `${JSON.stringify(k)}:${stableStringify(v)}`).join(",")}}`;
}

export function useDraftConfig(source: DeployConfig) {
  const [draft, setDraft] = useState<DeployConfig>(() => structuredClone(source));
  const [forceDirty, setForceDirty] = useState(false);

  const sourceKey = useMemo(() => stableStringify(source), [source]);
  const draftKey = useMemo(() => stableStringify(draft), [draft]);
  const dirty = forceDirty || draftKey !== sourceKey;

  useEffect(() => {
    if (!dirty) {
      setDraft(structuredClone(source));
    }
  }, [source, dirty]);

  function patchDraft(patch: Partial<DeployConfig>) {
    setDraft((prev) => ({ ...prev, ...patch }));
  }

  function patchPostInstall(patch: Partial<DeployConfig["post_install"]>) {
    setDraft((prev) => ({
      ...prev,
      post_install: { ...prev.post_install, ...patch },
    }));
  }

  function togglePostInstallItem(
    field: "winget_packages" | "builtin_tasks" | "scripts",
    val: string
  ) {
    setDraft((prev) => {
      const cur = prev.post_install[field] ?? [];
      const next = cur.includes(val) ? cur.filter((x) => x !== val) : [...cur, val];
      return {
        ...prev,
        post_install: { ...prev.post_install, [field]: next },
      };
    });
  }

  function addCustomPartition() {
    setDraft((prev) => {
      const cur = prev.custom_partitions ?? [];
      if (cur.length >= 4) return prev;
      const next: CustomPartitionSpec[] = [
        ...cur.map((p) => ({ ...p, fill_remaining: false })),
        {
          label: (["Windows", "Data", "Apps", "Backup"] as const)[cur.length] ?? `Data${cur.length}`,
          size_gb: 100,
          fill_remaining: true,
        },
      ];
      return { ...prev, custom_partitions: next };
    });
  }

  function updateCustomPartition(idx: number, patch: Partial<CustomPartitionSpec>) {
    setDraft((prev) => {
      const cur = [...(prev.custom_partitions ?? [])];
      cur[idx] = { ...cur[idx], ...patch };
      return { ...prev, custom_partitions: cur };
    });
  }

  function removeCustomPartition(idx: number) {
    setDraft((prev) => ({
      ...prev,
      custom_partitions: (prev.custom_partitions ?? []).filter((_, i) => i !== idx),
    }));
  }

  function resetDraft() {
    setDraft(structuredClone(source));
    setForceDirty(false);
  }

  return {
    draft,
    dirty,
    setDirty: setForceDirty,
    patchDraft,
    patchPostInstall,
    togglePostInstallItem,
    addCustomPartition,
    updateCustomPartition,
    removeCustomPartition,
    resetDraft,
  };
}

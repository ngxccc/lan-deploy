import { useEffect, useState } from "react";
import type { CustomPartitionSpec, DeployConfig } from "@/types/api";

export function useDraftConfig(source: DeployConfig) {
  const [draft, setDraft] = useState<DeployConfig>(() => structuredClone(source));
  const [dirty, setDirty] = useState(false);

  useEffect(() => {
    if (!dirty) {
      setDraft(structuredClone(source));
    }
  }, [source, dirty]);

  function patchDraft(patch: Partial<DeployConfig>) {
    setDirty(true);
    setDraft((prev) => ({ ...prev, ...patch }));
  }

  function patchPostInstall(patch: Partial<DeployConfig["post_install"]>) {
    setDirty(true);
    setDraft((prev) => ({
      ...prev,
      post_install: { ...prev.post_install, ...patch },
    }));
  }

  function togglePostInstallItem(
    field: "winget_packages" | "builtin_tasks" | "scripts",
    val: string
  ) {
    const cur = draft.post_install[field] ?? [];
    const next = cur.includes(val) ? cur.filter((x) => x !== val) : [...cur, val];
    patchPostInstall({ [field]: next });
  }

  function addCustomPartition() {
    const cur = draft.custom_partitions ?? [];
    if (cur.length >= 4) return;
    const next: CustomPartitionSpec[] = [
      ...cur.map((p) => ({ ...p, fill_remaining: false })),
      {
        label: (["Windows", "Data", "Apps", "Backup"] as const)[cur.length] ?? `Data${cur.length}`,
        size_gb: 100,
        fill_remaining: true,
      },
    ];
    patchDraft({ custom_partitions: next });
  }

  function updateCustomPartition(idx: number, patch: Partial<CustomPartitionSpec>) {
    const cur = [...(draft.custom_partitions ?? [])];
    cur[idx] = { ...cur[idx], ...patch };
    patchDraft({ custom_partitions: cur });
  }

  function removeCustomPartition(idx: number) {
    const cur = (draft.custom_partitions ?? []).filter((_, i) => i !== idx);
    patchDraft({ custom_partitions: cur });
  }

  function resetDraft() {
    setDraft(structuredClone(source));
    setDirty(false);
  }

  return {
    draft,
    dirty,
    setDirty,
    patchDraft,
    patchPostInstall,
    togglePostInstallItem,
    addCustomPartition,
    updateCustomPartition,
    removeCustomPartition,
    resetDraft,
  };
}

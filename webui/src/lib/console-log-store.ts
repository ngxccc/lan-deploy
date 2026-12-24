import { useSyncExternalStore } from "react";
import type { ConsoleLogEntry } from "@/types/api";

type Listener = () => void;

const EMPTY_LOGS: ConsoleLogEntry[] = [];

class ConsoleLogStore {
  private entries: ConsoleLogEntry[] = EMPTY_LOGS;
  private maxEntries = 500;
  private listeners = new Set<Listener>();

  private emit() {
    for (const listener of this.listeners) {
      listener();
    }
  }

  subscribe = (listener: Listener): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  getSnapshot = (): ConsoleLogEntry[] => this.entries;

  setMaxEntries(max: number) {
    if (Number.isFinite(max) && max > 0) {
      this.maxEntries = Math.floor(max);
    }
  }

  replace(next: ConsoleLogEntry[]) {
    this.entries = next.length > this.maxEntries ? next.slice(-this.maxEntries) : next;
    this.emit();
  }

  append(entry: ConsoleLogEntry) {
    const keep = Math.max(0, this.maxEntries - 1);
    const base = keep === 0 ? [] : this.entries.length > keep ? this.entries.slice(-keep) : this.entries;
    this.entries = [...base, entry];
    this.emit();
  }

  clear() {
    if (this.entries.length === 0) return;
    this.entries = EMPTY_LOGS;
    this.emit();
  }
}

export const consoleLogStore = new ConsoleLogStore();

export function useConsoleLogs(): ConsoleLogEntry[] {
  return useSyncExternalStore(consoleLogStore.subscribe, consoleLogStore.getSnapshot, () => EMPTY_LOGS);
}

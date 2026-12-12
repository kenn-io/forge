import { visitSetting } from "./visit-setting.js";

const STORAGE_KEY = "kenn-forge:repoTreeCollapsed";

const setting = visitSetting<Set<string>>(STORAGE_KEY, new Set(), {
  parse(text) {
    try {
      const parsed: unknown = JSON.parse(text);
      return Array.isArray(parsed) && parsed.every((v) => typeof v === "string") ? new Set(parsed) : undefined;
    } catch {
      return undefined;
    }
  },
  format: (value) => JSON.stringify([...value]),
});

export function createRepoTreeExpansionStore() {
  let collapsed = $state<Set<string>>(setting.value);

  function isCollapsed(id: string): boolean {
    return collapsed.has(id);
  }

  function toggle(id: string): void {
    const next = new Set(collapsed);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    collapsed = next;
    setting.set(next);
  }

  return { isCollapsed, toggle };
}

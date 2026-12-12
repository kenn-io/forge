import { Setting } from "@kenn-io/kit-ui";

const STORAGE_KEY = "kenn-forge:repoTreeCollapsed";

export function createRepoTreeExpansionStore() {
  const collapsed = new Setting<Set<string>>(STORAGE_KEY, new Set(), {
    parse(text) {
      try {
        const parsed: unknown = JSON.parse(text);
        return Array.isArray(parsed) ? new Set(parsed.filter((v): v is string => typeof v === "string")) : undefined;
      } catch {
        return undefined;
      }
    },
    format: (value) => JSON.stringify([...value]),
  });

  function isCollapsed(id: string): boolean {
    return collapsed.value.has(id);
  }

  function toggle(id: string): void {
    const next = new Set(collapsed.value);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    collapsed.set(next);
  }

  return { isCollapsed, toggle };
}

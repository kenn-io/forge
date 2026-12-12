import { visitSetting } from "./visit-setting.js";

export type CollapseSurface = "pulls" | "issues";

const STORAGE_KEYS: Record<CollapseSurface, string> = {
  pulls: "kenn-forge:collapsedRepos:pulls",
  issues: "kenn-forge:collapsedRepos:issues",
};

function collapsedSetting(surface: CollapseSurface) {
  return visitSetting<Set<string>>(STORAGE_KEYS[surface], new Set(), {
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
}

const settings = { pulls: collapsedSetting("pulls"), issues: collapsedSetting("issues") };

export function createCollapsedReposStore() {
  let collapsedInPulls = $state<Set<string>>(settings.pulls.value);
  let collapsedInIssues = $state<Set<string>>(settings.issues.value);

  function isCollapsed(surface: CollapseSurface, repoKey: string): boolean {
    if (surface === "pulls") return collapsedInPulls.has(repoKey);
    return collapsedInIssues.has(repoKey);
  }

  function toggle(surface: CollapseSurface, repoKey: string): void {
    if (surface === "pulls") {
      const next = new Set(collapsedInPulls);
      if (next.has(repoKey)) next.delete(repoKey);
      else next.add(repoKey);
      collapsedInPulls = next;
      settings.pulls.set(next);
    } else {
      const next = new Set(collapsedInIssues);
      if (next.has(repoKey)) next.delete(repoKey);
      else next.add(repoKey);
      collapsedInIssues = next;
      settings.issues.set(next);
    }
  }

  return {
    isCollapsed,
    toggle,
  };
}

export type CollapsedReposStore = ReturnType<typeof createCollapsedReposStore>;

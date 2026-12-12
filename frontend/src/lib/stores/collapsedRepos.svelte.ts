import { Setting } from "@kenn-io/kit-ui";

export type CollapseSurface = "pulls" | "issues";

const STORAGE_KEYS: Record<CollapseSurface, string> = {
  pulls: "kenn-forge:collapsedRepos:pulls",
  issues: "kenn-forge:collapsedRepos:issues",
};

function collapsedSetting(surface: CollapseSurface): Setting<Set<string>> {
  return new Setting(STORAGE_KEYS[surface], new Set(), {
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

export function createCollapsedReposStore() {
  let collapsedInPulls = $state<Set<string>>(collapsedSetting("pulls").value);
  let collapsedInIssues = $state<Set<string>>(collapsedSetting("issues").value);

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
      collapsedSetting("pulls").set(next);
    } else {
      const next = new Set(collapsedInIssues);
      if (next.has(repoKey)) next.delete(repoKey);
      else next.add(repoKey);
      collapsedInIssues = next;
      collapsedSetting("issues").set(next);
    }
  }

  return {
    isCollapsed,
    toggle,
  };
}

export type CollapsedReposStore = ReturnType<typeof createCollapsedReposStore>;

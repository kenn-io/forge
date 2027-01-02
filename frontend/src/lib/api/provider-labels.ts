import { canonicalProvider } from "./provider-routes.js";

const displayLabels: Record<string, string> = {
  github: "GitHub",
  gitlab: "GitLab",
  forgejo: "Forgejo",
  gitea: "Gitea",
  bitbucket: "Bitbucket",
};

// providerDisplayLabel maps a provider key to its user-facing label.
// Unknown providers fall back to the raw key so UI copy still renders.
export function providerDisplayLabel(provider: string): string {
  return displayLabels[canonicalProvider(provider)] ?? provider;
}

// singleProviderDisplayLabel returns the provider's display label when every
// entry belongs to the same provider, or null when multiple or zero providers
// are present.
export function singleProviderDisplayLabel(providers: ReadonlyArray<string>): string | null {
  let single: string | null = null;
  for (const raw of providers) {
    const normalized = canonicalProvider(raw);
    if (!normalized) continue;
    if (single === null) single = normalized;
    else if (single !== normalized) return null;
  }
  return single === null ? null : providerDisplayLabel(single);
}

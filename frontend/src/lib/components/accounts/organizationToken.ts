// Settings > Accounts opens its organization token form when the page URL
// names an organization, so other views can link straight to it.
export function accountsPath(organization?: string): string {
  const params = new URLSearchParams({ section: "settings-accounts" });
  if (organization) params.set("organization", organization);
  return `/settings?${params}`;
}

export function organizationTokenTarget(search: string): string | undefined {
  return new URLSearchParams(search).get("organization")?.trim() || undefined;
}

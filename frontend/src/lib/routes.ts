import { providerRouteParams, type ProviderRouteRef as APIProviderRouteRef } from "./api/provider-routes.js";
import { repositoryKeyFromWire, repositoryKeyToWire, type RepositoryKey } from "./api/repository-key.js";

export type RepositoryRouteRef = {
  provider: string;
  platformHost?: string | undefined;
  repositoryKey?: RepositoryKey | undefined;
  owner: string;
  name: string;
  repoPath: string;
};

export type ProviderRouteRef = {
  provider: string;
  platformHost?: string | undefined;
  repoPath: string;
};

export type NumberedRouteItemRef = RepositoryRouteRef & {
  number: number;
  commentAnchor?: string | undefined;
};

export type PullRequestRouteRef = NumberedRouteItemRef;

export type IssueRouteRef = NumberedRouteItemRef;

export type RoutedItemRef = (PullRequestRouteRef & { itemType: "pr" }) | (IssueRouteRef & { itemType: "issue" });

export type FocusListRouteRef = {
  itemType: "mrs" | "issues";
  repo?: string | undefined;
};

export type RepoBrowserViewMode = "source" | "preview";

export type RepoBrowserRouteRef = RepositoryRouteRef & {
  refType?: string | undefined;
  refName?: string | undefined;
  refSHA?: string | undefined;
  path?: string | undefined;
  viewMode?: RepoBrowserViewMode | undefined;
  anchor?: string | undefined;
};

export function buildPullRequestRoute(ref: PullRequestRouteRef): string {
  return withCommentAnchor(buildProviderPullRequestRoute(providerRouteRef(ref)), ref.commentAnchor);
}

export function buildPullRequestFilesRoute(ref: PullRequestRouteRef): string {
  return buildProviderPullRequestFilesRoute(providerRouteRef(ref));
}

export function buildProviderPullRequestRoute(ref: ProviderRouteRef & { number: number }): string {
  return providerItemPath("pulls", ref);
}

export function buildProviderPullRequestFilesRoute(ref: ProviderRouteRef & { number: number }): string {
  return `${providerItemPath("pulls", ref)}/files`;
}

export function buildIssueRoute(ref: IssueRouteRef): string {
  return withCommentAnchor(buildProviderIssueRoute(providerRouteRef(ref)), ref.commentAnchor);
}

// Some providers write "#42" for both pull requests and issues. This address is
// the issue's, marked so that the app looks the number up before it opens one.
export function buildUntypedItemRoute(ref: NumberedRouteItemRef): string {
  return withCommentAnchor(`${buildProviderIssueRoute(providerRouteRef(ref))}?type=unknown`, ref.commentAnchor);
}

export function buildProviderIssueRoute(ref: ProviderRouteRef & { number: number }): string {
  return providerItemPath("issues", ref);
}

export function buildFocusPullRequestRoute(ref: PullRequestRouteRef): string {
  return withCommentAnchor(
    withRepositoryKey(`/focus${buildProviderPullRequestRoute(providerRouteRef(ref))}`, ref.repositoryKey),
    ref.commentAnchor,
  );
}

export function buildFocusPullRequestFilesRoute(ref: PullRequestRouteRef): string {
  return withRepositoryKey(`/focus${buildProviderPullRequestFilesRoute(providerRouteRef(ref))}`, ref.repositoryKey);
}

export function buildFocusIssueRoute(ref: IssueRouteRef): string {
  return withCommentAnchor(
    withRepositoryKey(`/focus${buildProviderIssueRoute(providerRouteRef(ref))}`, ref.repositoryKey),
    ref.commentAnchor,
  );
}

function withCommentAnchor(route: string, commentAnchor: string | undefined): string {
  return commentAnchor ? `${route}#${encodeURIComponent(commentAnchor)}` : route;
}

// Owner/name is a mutable route that another repository can take over. A
// focus detail opened from a row with verified identity carries that identity,
// so the detail rejects a replacement repository's same-number item.
function withRepositoryKey(path: string, repositoryKey: RepositoryKey | undefined): string {
  const params = repositoryKeyQuery(repositoryKey);
  return params.size > 0 ? `${path}?${params.toString()}` : path;
}

function repositoryKeyQuery(repositoryKey: RepositoryKey | undefined): URLSearchParams {
  const params = new URLSearchParams();
  for (const [field, value] of Object.entries(repositoryKeyToWire(repositoryKey))) params.set(field, String(value));
  return params;
}

export function parseRepositoryKeyQuery(params: URLSearchParams): RepositoryKey | undefined {
  return repositoryKeyFromWire({
    platform_repo_id: Number(params.get("platform_repo_id")),
    bitbucket_repository_uuid: params.get("bitbucket_repository_uuid"),
  });
}

export function buildFocusListRoute(ref: FocusListRouteRef): string {
  const route = `/focus/${ref.itemType}`;
  return ref.repo ? `${route}?repo=${encodeURIComponent(ref.repo)}` : route;
}

export function buildRepoBrowserRoute(ref: RepoBrowserRouteRef): string {
  const params = new URLSearchParams();
  params.set("provider", requireRouteText(ref.provider, "provider"));
  if (ref.platformHost) params.set("platform_host", ref.platformHost);
  params.set("repo_path", trimSlashes(requireRouteText(ref.repoPath, "repoPath")));
  if (ref.refType) params.set("ref_type", ref.refType);
  if (ref.refName) params.set("ref_name", ref.refName);
  if (ref.refSHA) params.set("ref_sha", ref.refSHA);
  if (ref.path) params.set("path", ref.path);
  if (ref.viewMode && ref.viewMode !== "source") params.set("mode", ref.viewMode);
  const route = `/repo/browser?${params.toString()}`;
  return ref.anchor ? `${route}#${encodeURIComponent(ref.anchor)}` : route;
}

export function buildRoutedItemRoute(ref: RoutedItemRef, options: { focus?: boolean } = {}): string {
  if (ref.itemType === "pr") {
    return options.focus ? buildFocusPullRequestRoute(ref) : buildPullRequestRoute(ref);
  }
  return options.focus ? buildFocusIssueRoute(ref) : buildIssueRoute(ref);
}

function requireRouteText(value: string, field: string): string {
  if (!value) {
    throw new Error(`missing route ${field}`);
  }
  return value;
}

// Linear-time trim: the equivalent /^\/+|\/+$/g regex is quadratic on
// long slash runs (CodeQL js/polynomial-redos) for paths that flow in
// from API data.
function trimSlashes(value: string): string {
  let start = 0;
  let end = value.length;
  while (start < end && value[start] === "/") start++;
  while (end > start && value[end - 1] === "/") end--;
  return value.slice(start, end);
}

function providerRouteRef(ref: NumberedRouteItemRef): ProviderRouteRef & { number: number } {
  return {
    provider: ref.provider,
    platformHost: ref.platformHost,
    repoPath: ref.repoPath,
    number: ref.number,
  };
}

function providerItemPath(kind: "pulls" | "issues" | "queues", ref: ProviderRouteRef & { number: number }): string {
  const routeRef = providerRouteParts(ref);
  const encodedProvider = encodeURIComponent(routeRef.provider);
  const encodedOwner = encodeURIComponent(routeRef.owner);
  const encodedName = encodeURIComponent(routeRef.name);
  const encodedNumber = encodeURIComponent(ref.number.toString());
  if (routeRef.platform_host) {
    return `/host/${encodeURIComponent(routeRef.platform_host)}/${kind}/${encodedProvider}/${encodedOwner}/${encodedName}/${encodedNumber}`;
  }
  return `/${kind}/${encodedProvider}/${encodedOwner}/${encodedName}/${encodedNumber}`;
}

function providerRouteParts(ref: ProviderRouteRef): ReturnType<typeof providerRouteParams> {
  const repoPath = trimSlashes(requireRouteText(ref.repoPath, "repoPath"));
  const pathParts = repoPath.split("/").filter(Boolean);
  if (pathParts.length < 2) {
    throw new Error("missing route repoPath owner/name");
  }
  const owner = pathParts.slice(0, -1).join("/");
  const name = pathParts[pathParts.length - 1]!;
  return providerRouteParams({
    provider: requireRouteText(ref.provider, "provider"),
    platformHost: ref.platformHost,
    owner,
    name,
    repoPath,
  } satisfies APIProviderRouteRef);
}

export type WorklistDetailTab = "conversation" | "files";

export type WorklistItemSelection = RoutedItemRef & { detailTab: WorklistDetailTab };

export function buildMergeQueuesRoute(): string {
  return "/queues";
}

/** A pull request opened beside the merge queues. */
export function buildMergeQueuePullRoute(ref: PullRequestRouteRef, tab?: "files"): string {
  const path = providerItemPath("queues", providerRouteRef(ref));
  return tab === "files" ? `${path}/files` : path;
}

export function buildWorklistsRoute(): string {
  return "/worklists";
}

export function buildWorklistRoute(worklistId: number, selected?: WorklistItemSelection | null): string {
  const route = `/worklists/${encodeURIComponent(worklistId.toString())}`;
  if (!selected) return route;
  const params = new URLSearchParams();
  params.set("selected", `${selected.itemType}:${selected.number}`);
  params.set("provider", selected.provider);
  if (selected.platformHost) params.set("platform_host", selected.platformHost);
  params.set("repo_path", selected.repoPath);
  for (const [field, value] of repositoryKeyQuery(selected.repositoryKey)) params.set(field, value);
  if (selected.itemType === "pr" && selected.detailTab === "files") params.set("selected_tab", "files");
  return `${route}?${params.toString()}`;
}

export function buildMobileWorklistRoute(worklistId?: number): string {
  return worklistId === undefined ? "/m/worklists" : `/m/worklists/${encodeURIComponent(worklistId.toString())}`;
}

export function parseWorklistSelection(search: string): WorklistItemSelection | null {
  const params = new URLSearchParams(search.startsWith("?") ? search.slice(1) : search);
  const match = params.get("selected")?.match(/^(pr|issue):(\d+)$/);
  const provider = params.get("provider")?.trim();
  const repoPath = trimSlashes(params.get("repo_path") ?? "");
  if (!match || !provider) return null;
  const parts = repoPath.split("/").filter(Boolean);
  if (parts.length < 2) return null;
  const itemType = match[1] as "pr" | "issue";
  const platformHost = params.get("platform_host")?.trim();
  const repositoryKey = parseRepositoryKeyQuery(params);
  return {
    itemType,
    provider,
    ...(platformHost && { platformHost }),
    ...(repositoryKey && { repositoryKey }),
    repoPath,
    owner: parts.slice(0, -1).join("/"),
    name: parts[parts.length - 1]!,
    number: parseInt(match[2]!, 10),
    detailTab: itemType === "pr" && params.get("selected_tab") === "files" ? "files" : "conversation",
  };
}

import { canonicalProvider } from "../api/provider-routes.js";
import { buildRoutedItemRoute, buildUntypedItemRoute, type RepositoryRouteRef } from "../routes.js";
import { withBasePath } from "../stores/router.svelte.js";
import { isSafeExternalHTTPURL } from "./safe-external-url.js";

export type ItemReferenceType = "pr" | "issue";

export const GITHUB_COMMENT_ANCHOR_RE = /^(?:issuecomment-|discussion_r|pullrequestreview-)\d+$/;

export type ResolvableItemReference = RepositoryRouteRef & {
  number: number;
  itemType?: ItemReferenceType | undefined;
  externalUrl?: string | undefined;
  webURL?: string | undefined;
  commentAnchor?: string | undefined;
};

export type ItemReferenceDataAttributes = {
  "data-provider": string;
  "data-owner": string;
  "data-name": string;
  "data-repo-path": string;
  "data-number": string;
  "data-platform-host"?: string | undefined;
  "data-item-type"?: ItemReferenceType | undefined;
  "data-external-url"?: string | undefined;
  "data-comment-anchor"?: string | undefined;
};

export type ItemReferenceLink = {
  href: string;
  dataAttributes: ItemReferenceDataAttributes;
};

const defaultHosts: Record<string, string> = {
  github: "github.com",
  gitlab: "gitlab.com",
  bitbucket: "bitbucket.org",
};

function providerHost(provider: string, platformHost: string | undefined): string | null {
  return platformHost?.trim() || defaultHosts[canonicalProvider(provider)] || null;
}

function encodeRepoPath(repoPath: string): string {
  return repoPath
    .split("/")
    .filter(Boolean)
    .map((part) => encodeURIComponent(part))
    .join("/");
}

// Returns the normalized repository web URL when provided and safe, undefined
// when absent, or null when a non-empty webURL is unsafe and must be rejected.
function normalizedRepoWebURL(
  provider: string,
  host: string,
  rawWebURL: string | undefined,
): string | null | undefined {
  const trimmed = rawWebURL?.trim();
  if (!trimmed) return undefined;
  if (!isSafeExternalHTTPURL(trimmed)) return null;
  let stripped = trimmed.replace(/\/+$/, "");
  if (provider === "bitbucket" && host.toLowerCase() !== "bitbucket.org" && stripped.endsWith("/browse")) {
    stripped = stripped.slice(0, -"/browse".length);
  }
  return stripped;
}

export function buildProviderIssueListURL(
  ref: Pick<RepositoryRouteRef, "provider" | "platformHost" | "repoPath"> & { webURL?: string | undefined },
): string | undefined {
  const provider = canonicalProvider(ref.provider);
  const host = providerHost(provider, ref.platformHost);
  const repoPath = encodeRepoPath(ref.repoPath);
  if (!host || !repoPath || (provider === "bitbucket" && host.toLowerCase() !== "bitbucket.org")) return undefined;
  const repoBase = normalizedRepoWebURL(provider, host, ref.webURL);
  if (repoBase === null) return undefined;
  const repoURL = repoBase ?? `https://${host}/${repoPath}`;
  const issueListURL = `${repoURL}${provider === "gitlab" ? "/-/issues" : "/issues"}`;
  return isSafeExternalHTTPURL(issueListURL) ? issueListURL : undefined;
}

export function buildCanonicalProviderItemURL(ref: ResolvableItemReference): string | undefined {
  if (ref.itemType !== "pr") {
    const issueListURL = buildProviderIssueListURL(ref);
    return issueListURL ? `${issueListURL}/${encodeURIComponent(ref.number.toString())}` : undefined;
  }
  const host = providerHost(ref.provider, ref.platformHost);
  const repoPath = encodeRepoPath(ref.repoPath);
  if (!host || !repoPath) return undefined;
  const provider = canonicalProvider(ref.provider);
  const number = encodeURIComponent(ref.number.toString());
  const repoBase = normalizedRepoWebURL(provider, host, ref.webURL);
  if (repoBase === null) return undefined;
  if (provider === "bitbucket" && host.toLowerCase() !== "bitbucket.org") {
    const base =
      repoBase ?? `https://${host}/projects/${encodeURIComponent(ref.owner)}/repos/${encodeURIComponent(ref.name)}`;
    return `${base}/pull-requests/${number}`;
  }
  let itemPath: string;
  if (provider === "gitlab") {
    itemPath = `/-/merge_requests/${number}`;
  } else if (provider === "bitbucket") {
    itemPath = `/pull-requests/${number}`;
  } else if (provider === "github") {
    itemPath = `/pull/${number}`;
  } else {
    itemPath = `/pulls/${number}`;
  }
  return `${repoBase ?? `https://${host}/${repoPath}`}${itemPath}`;
}

// Only previews ask for these tabs. Recognizing them elsewhere would send a
// click to the pull request in Forge instead of the linked tab.
function pullRequestTabs(provider: string, host: string): readonly string[] {
  switch (provider) {
    case "github":
      return ["files", "changes", "commits", "checks"];
    case "gitlab":
      return ["diffs", "commits", "pipelines"];
    case "bitbucket":
      return host.toLowerCase() === "bitbucket.org" ? ["diff", "commits", "activity"] : ["diff", "commits", "builds"];
    default:
      return ["files", "commits"];
  }
}

export type ItemURLOptions = { pullRequestTabs?: boolean };

// Recognizes a pasted provider URL that points at a pull request or issue on
// the same host as the repository being rendered, so it can become an
// in-app item reference instead of an external link. Returns null for any
// other URL, including other hosts and non-item pages.
export function parseProviderItemURL(
  raw: string,
  repo: { provider: string; platformHost?: string | undefined },
  options: ItemURLOptions = {},
): ResolvableItemReference | null {
  const host = providerHost(repo.provider, repo.platformHost);
  if (!host) return null;
  let url: URL;
  try {
    url = new URL(raw);
    if (url.protocol !== "https:" && url.protocol !== "http:") return null;
    if (url.host !== new URL(`${url.protocol}//${host}`).host) return null;
  } catch {
    return null;
  }
  const provider = canonicalProvider(repo.provider);
  const segments = url.pathname
    .split("/")
    .filter(Boolean)
    .map((part) => {
      try {
        return decodeURIComponent(part);
      } catch {
        return part;
      }
    });
  const isTab =
    options.pullRequestTabs === true && pullRequestTabs(provider, host).includes(segments[segments.length - 1] ?? "");
  if (isTab) segments.pop();
  let itemType: ItemReferenceType;
  let repoSegments: string[];
  let numberText: string;
  if (provider === "bitbucket" && host.toLowerCase() !== "bitbucket.org") {
    if (
      (segments.length !== 6 && !(segments.length === 7 && segments[6] === "overview")) ||
      segments[0] !== "projects" ||
      segments[2] !== "repos" ||
      segments[4] !== "pull-requests"
    )
      return null;
    itemType = "pr";
    repoSegments = [segments[1]!, segments[3]!];
    numberText = segments[5]!;
  } else if (provider === "gitlab") {
    const marker = segments.lastIndexOf("-");
    if (marker >= 1) {
      if (segments.length !== marker + 3) return null;
      const kind = segments[marker + 1];
      if (kind === "merge_requests") itemType = "pr";
      else if (kind === "issues" || kind === "work_items") itemType = "issue";
      else return null;
      repoSegments = segments.slice(0, marker);
      numberText = segments[marker + 2]!;
    } else {
      // Legacy GitLab URLs omit the `/-/` separator.
      if (segments.length < 4) return null;
      const kind = segments[segments.length - 2];
      if (kind === "merge_requests") itemType = "pr";
      else if (kind === "issues") itemType = "issue";
      else return null;
      repoSegments = segments.slice(0, -2);
      numberText = segments[segments.length - 1]!;
    }
  } else {
    const kind = segments[2];
    // Bitbucket Cloud puts the title after the number, as in 12/fix-login. A
    // title can have the name of a tab, which only a tab after it shows.
    const hasTitle =
      provider === "bitbucket" &&
      kind === "pull-requests" &&
      segments.length === 5 &&
      (isTab || !pullRequestTabs(provider, host).includes(segments[4]!));
    if (segments.length !== 4 && !hasTitle) return null;
    if (kind === "issues") itemType = "issue";
    else if (kind === (provider === "github" ? "pull" : provider === "bitbucket" ? "pull-requests" : "pulls"))
      itemType = "pr";
    else return null;
    repoSegments = segments.slice(0, 2);
    numberText = segments[3]!;
  }
  if (isTab && itemType !== "pr") return null;
  if (!/^\d+$/.test(numberText) || repoSegments.length < 2) return null;
  const name = repoSegments[repoSegments.length - 1]!;
  const owner = repoSegments.slice(0, -1).join("/");
  let commentAnchor: string | undefined;
  if (provider === "github" && url.hash.length > 1) {
    let rawAnchor = url.hash.slice(1);
    try {
      rawAnchor = decodeURIComponent(rawAnchor);
    } catch {
      // Leave malformed percent-encoding as-is so validation rejects it.
    }
    if (GITHUB_COMMENT_ANCHOR_RE.test(rawAnchor)) {
      commentAnchor = rawAnchor;
    }
  }
  return {
    provider: repo.provider,
    platformHost: repo.platformHost,
    owner,
    name,
    repoPath: repoSegments.join("/"),
    number: parseInt(numberText, 10),
    itemType,
    externalUrl: url.toString(),
    ...(commentAnchor ? { commentAnchor } : {}),
  };
}

export type ProviderContext = { provider: string; platformHost?: string | undefined };

// Tries each known provider host, then the providers' public hosts, so a
// link to any repository on a host Forge knows about becomes a reference.
export function parseKnownProviderItemURL(
  raw: string,
  contexts: ReadonlyArray<ProviderContext>,
  options: ItemURLOptions = {},
): ResolvableItemReference | null {
  for (const context of [...contexts, { provider: "github" }, { provider: "gitlab" }, { provider: "bitbucket" }]) {
    const ref = parseProviderItemURL(raw, context, options);
    if (ref) return ref;
  }
  return null;
}

// The href carries the base path so modifier clicks, new tabs, and copied
// links reach Forge. Plain clicks route from the data attributes instead.
export function buildItemReferenceHref(ref: ResolvableItemReference): string {
  if (ref.itemType === "pr") {
    return withBasePath(buildRoutedItemRoute({ ...ref, itemType: "pr" }));
  }
  if (ref.itemType === "issue") {
    return withBasePath(buildRoutedItemRoute({ ...ref, itemType: "issue" }));
  }
  return withBasePath(buildUntypedItemRoute(ref));
}

export function itemReferenceDataAttributes(ref: ResolvableItemReference): ItemReferenceDataAttributes {
  const externalUrl = ref.externalUrl ?? buildCanonicalProviderItemURL(ref);
  return {
    "data-provider": ref.provider,
    ...(ref.platformHost && {
      "data-platform-host": ref.platformHost,
    }),
    "data-owner": ref.owner,
    "data-name": ref.name,
    "data-repo-path": ref.repoPath,
    "data-number": ref.number.toString(),
    ...(ref.itemType && {
      "data-item-type": ref.itemType,
    }),
    ...(externalUrl && {
      "data-external-url": externalUrl,
    }),
    ...(ref.commentAnchor && {
      "data-comment-anchor": ref.commentAnchor,
    }),
  };
}

export function buildItemReferenceLink(ref: ResolvableItemReference): ItemReferenceLink {
  return {
    href: buildItemReferenceHref(ref),
    dataAttributes: itemReferenceDataAttributes(ref),
  };
}

function escapeAttribute(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll('"', "&quot;").replaceAll("<", "&lt;").replaceAll(">", "&gt;");
}

export function itemReferenceAnchorAttributes(ref: ResolvableItemReference, className = "item-ref"): string {
  const link = buildItemReferenceLink(ref);
  const attrs: Array<[string, string | undefined]> = [
    ["class", className],
    ["href", link.href],
    ["data-provider", link.dataAttributes["data-provider"]],
    ["data-platform-host", link.dataAttributes["data-platform-host"]],
    ["data-owner", link.dataAttributes["data-owner"]],
    ["data-name", link.dataAttributes["data-name"]],
    ["data-repo-path", link.dataAttributes["data-repo-path"]],
    ["data-number", link.dataAttributes["data-number"]],
    ["data-item-type", link.dataAttributes["data-item-type"]],
    ["data-external-url", link.dataAttributes["data-external-url"]],
    ["data-comment-anchor", link.dataAttributes["data-comment-anchor"]],
  ];
  return attrs
    .filter(([, value]) => value !== undefined)
    .map(([name, value]) => `${name}="${escapeAttribute(value!)}"`)
    .join(" ");
}

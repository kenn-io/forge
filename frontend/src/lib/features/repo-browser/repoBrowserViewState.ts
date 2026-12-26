import { resolvedPlatformHost } from "../../api/provider-routes.js";
import type { RepoBrowserRef } from "../../api/types.js";
import type { RepositoryRouteRef } from "../../routes.js";

const markdownExtensions = new Set([".md", ".mdx"]);

export function isRepoBrowserMarkdownPath(path: string | null | undefined): boolean {
  if (!path) return false;
  return markdownExtensions.has(extension(path));
}

export function formatRepoBrowserFileSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const kib = bytes / 1024;
  // Round before picking the unit, so 1023.99 KB reads "1 MB" rather than "1024 KB".
  if (Math.round(kib) < 1024) return `${formatDecimal(kib)} KB`;
  const mib = kib / 1024;
  if (Math.round(mib) < 1024) return `${formatDecimal(mib)} MB`;
  return `${formatDecimal(mib / 1024)} GB`;
}

const commitDateFormatter = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
});

export function formatRepoBrowserCommitDate(value: string | null | undefined): string {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return commitDateFormatter.format(date);
}

export function formatRepoBrowserCommitAge(value: string | null | undefined, now: Date = new Date()): string {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime()) || Number.isNaN(now.getTime())) return "";
  const diffMs = Math.max(0, now.getTime() - date.getTime());
  const minuteMs = 60 * 1000;
  const hourMs = 60 * minuteMs;
  const dayMs = 24 * hourMs;
  if (diffMs < hourMs) return `${Math.max(1, Math.floor(diffMs / minuteMs))}m`;
  if (diffMs < dayMs) return `${Math.floor(diffMs / hourMs)}h`;
  const days = Math.floor(diffMs / dayMs);
  if (days < 14) return `${days}d`;
  const weeks = Math.floor(days / 7);
  if (weeks < 10) return `${weeks}w`;
  const months = Math.floor(days / 30);
  if (months < 18) return `${months}mo`;
  return `${Math.floor(days / 365)}y`;
}

function basename(path: string): string {
  return (
    path
      .split(/[\\/]+/)
      .filter(Boolean)
      .at(-1) ?? ""
  );
}

function extension(path: string): string {
  const base = basename(path).toLowerCase();
  const dot = base.lastIndexOf(".");
  return dot >= 0 ? base.slice(dot) : "";
}

function formatDecimal(value: number): string {
  return value >= 10 ? value.toFixed(0) : value.toFixed(1).replace(/\.0$/, "");
}

// webURL is the repository's page on the provider.
export function buildForgeHref(
  value: Pick<RepositoryRouteRef, "provider" | "platformHost">,
  webURL: string | null,
  ref: RepoBrowserRef | null,
  path: string | null,
): string | null {
  if (!webURL || !ref || !path || path.includes("\0")) return null;
  const encodedPath = path.split("/").map(encodeURIComponent).join("/");
  const encodedRef = encodeURIComponent(ref.name || ref.sha);
  if (value.provider === "gitlab") {
    return `${webURL}/-/blob/${encodedRef}/${encodedPath}`;
  }
  if (value.provider === "bitbucket") {
    if (resolvedPlatformHost(value.provider, value.platformHost).toLowerCase() === "bitbucket.org") {
      return `${webURL}/src/${encodeURIComponent(ref.sha)}/${encodedPath}`;
    }
    return `${webURL}/browse/${encodedPath}?at=${encodeURIComponent(ref.sha)}`;
  }
  if (value.provider === "forgejo" || value.provider === "gitea") {
    const refKind = ref.type === "tag" ? "tag" : ref.type === "commit" ? "commit" : "branch";
    return `${webURL}/src/${refKind}/${encodedRef}/${encodedPath}`;
  }
  return `${webURL}/blob/${encodedRef}/${encodedPath}`;
}

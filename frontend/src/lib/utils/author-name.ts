import { isBitbucketCloud } from "./bot-author.js";

/**
 * The name to show for a pull request or issue author. A Bitbucket Cloud pull
 * carries the account UUID in Author and the person's name beside it.
 */
export function authorName(
  item: { Author: string; AuthorDisplayName?: string },
  repo: { provider: string; platform_host?: string | undefined } | undefined,
): string {
  return (isBitbucketCloud(repo?.provider, repo?.platform_host) && item.AuthorDisplayName) || item.Author;
}

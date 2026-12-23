const GITLAB_RESOURCE_BOT_USERNAME = /^(?:project|group)_\d+_bot_[a-z0-9]+$/;

/** Whether a PR or issue author is a bot account on its provider. */
export function isBotAuthor(login: string, provider?: string, host?: string): boolean {
  if (isBitbucketCloud(provider, host)) return false;
  const author = login.toLowerCase();
  if (author.endsWith("-bot")) return true;
  if (provider === "github") return author.endsWith("[bot]");
  return provider === "gitlab" && GITLAB_RESOURCE_BOT_USERNAME.test(author);
}

export function isBitbucketCloud(provider?: string, host?: string): boolean {
  return provider === "bitbucket" && host === "bitbucket.org";
}

function isLoopback(hostname: string): boolean {
  const host = hostname
    .replace(/^\[|\]$/g, "")
    .replace(/\.$/, "")
    .toLowerCase();
  // URL parsing writes an IPv4-mapped loopback such as [::ffff:127.0.0.1] as [::ffff:7f00:1].
  return (
    host === "localhost" ||
    host === "::1" ||
    /^(?:::ffff:)?127\.\d+\.\d+\.\d+$/.test(host) ||
    /^::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}$/.test(host)
  );
}

/**
 * Addresses a phone may use for this server, best first: the address this
 * browser reached Forge on unless it is loopback, then the server's own
 * suggestions.
 */
export function mobileServerSuggestions(
  location: Pick<Location, "origin" | "hostname">,
  basePath: string,
  serverURLs: readonly string[],
): string[] {
  const suggestions = isLoopback(location.hostname) ? [] : [location.origin + basePath.replace(/\/+$/, "")];
  for (const url of serverURLs) if (!suggestions.includes(url)) suggestions.push(url);
  return suggestions;
}

/** Returns why the phone could not use this server URL, or null when it can. */
export function mobileServerURLProblem(input: string): string | null {
  let url: URL;
  try {
    url = new URL(input.trim());
  } catch {
    return "Enter the full server URL, including http:// or https://.";
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") return "Use an http:// or https:// server URL.";
  if (url.username || url.password || url.search || url.hash) {
    return "Enter the server URL without credentials, query parameters, or a fragment.";
  }
  if (isLoopback(url.hostname)) return "A phone cannot reach this computer's loopback address.";
  return null;
}

/** The kenn:// link the Android app opens to prefill its connection form. */
export function mobileConnectLink(server: string, token: string): string {
  const query = new URLSearchParams({ server: server.trim().replace(/\/+$/, "") });
  if (token.trim()) query.set("token", token.trim());
  return `kenn://kenn-forge/connect?${query.toString()}`;
}

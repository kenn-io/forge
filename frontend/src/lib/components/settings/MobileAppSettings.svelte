<script lang="ts">
  import { Button, Checkbox, TextInput } from "@kenn-io/kit-ui";
  import { encode } from "uqr";
  import type { Settings } from "../../api/types.js";
  import { runtimeBasePath } from "../../api/runtime-base.js";
  import { mobileConnectLink, mobileServerSuggestions, mobileServerURLProblem } from "./mobileConnection.js";

  interface Props {
    mobile: Settings["mobile"];
  }

  let { mobile }: Props = $props();

  const suggestions = $derived(mobileServerSuggestions(window.location, runtimeBasePath(), mobile.server_urls));
  // The field starts at the best suggestion until the user edits it.
  let edited = $state<string | null>(null);
  const server = $derived(edited ?? suggestions[0] ?? "");
  // The token lives only in this component; it is never saved or sent to Forge.
  let includeToken = $state(false);
  let token = $state("");

  const problem = $derived(server.trim() ? mobileServerURLProblem(server) : null);
  const link = $derived(
    server.trim() && !problem ? mobileConnectLink(server, mobile.require_auth && includeToken ? token : "") : "",
  );
  const qr = $derived.by(() => {
    if (!link) return null;
    let encoded: ReturnType<typeof encode>;
    try {
      encoded = encode(link, { ecc: "M", border: 4 });
    } catch (error) {
      // uqr throws RangeError when the text does not fit in any QR version.
      if (error instanceof RangeError) return { tooLong: true as const };
      throw error;
    }
    const { data, size } = encoded;
    let path = "";
    data.forEach((row, y) => row.forEach((dark, x) => {
      if (dark) path += `M${x} ${y}h1v1h-1z`;
    }));
    return { path, size };
  });
</script>

<div class="mobile-settings">
  <label class="field">
    <span class="field-label">Server URL</span>
    <TextInput
      block
      type="url"
      value={server}
      oninput={(value) => (edited = value)}
      placeholder="https://forge.example.ts.net"
      invalid={!!problem}
      ariaLabel="Server URL"
      autocomplete="off"
    />
    {#if problem}
      <span class="field-error" role="alert">{problem}</span>
    {:else}
      <span class="field-help">The address your phone uses to reach this Forge.</span>
    {/if}
  </label>

  {#if suggestions.some((suggestion) => suggestion !== server)}
    <div class="suggestions" aria-labelledby="mobile-other-addresses" role="group">
      <span id="mobile-other-addresses" class="field-help">Other addresses</span>
      {#each suggestions.filter((suggestion) => suggestion !== server) as suggestion (suggestion)}
        <Button size="sm" type="button" onclick={() => (edited = suggestion)}>{suggestion}</Button>
      {/each}
    </div>
  {/if}

  {#if mobile.require_auth}
    <Checkbox class="toggle-row" bind:checked={includeToken} ariaLabel="Include an auth token">
      <span>
        <span class="field-label">Include an auth token</span>
        <span class="field-help">
          {mobile.tailscale_serve
            ? "Not needed when the phone connects through Tailscale Serve."
            : "This server requires a token unless a proxy signs you in."}
        </span>
      </span>
    </Checkbox>
    {#if includeToken}
      <label class="field">
        <span class="field-label">Auth token</span>
        <TextInput block type="password" bind:value={token} ariaLabel="Auth token" autocomplete="off" />
        <span class="field-help">
          Copy it from the <code>auth_token</code> file in Forge's data directory. Anyone who sees this code can use the token.
        </span>
      </label>
    {/if}
  {/if}

  {#if qr && "tooLong" in qr}
    <p class="field-error" role="alert">This address and token are too long for a QR code. Shorten them.</p>
  {:else if qr}
    <figure class="qr">
      <svg
        role="img"
        aria-label="QR code for the Forge Android app"
        viewBox="0 0 {qr.size} {qr.size}"
        shape-rendering="crispEdges"
      >
        <rect width={qr.size} height={qr.size} fill="#fff" />
        <path d={qr.path} fill="#000" />
      </svg>
      <figcaption>Scan with your phone's camera. The Forge app asks before it connects.</figcaption>
    </figure>
  {/if}
</div>

<style>
  .mobile-settings {
    display: flex;
    flex-direction: column;
    gap: var(--space-5);
    max-width: 36rem;
  }

  :global(.mobile-settings .toggle-row) {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: var(--space-4);
  }

  :global(.mobile-settings .toggle-row .kit-checkbox__box) {
    order: 2;
    margin-top: 2px;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 4px;
    min-width: 0;
  }

  .field-label {
    display: block;
    color: var(--text-primary);
    font-size: var(--font-size-sm);
    font-weight: 600;
  }

  .field-help,
  .field-error,
  figcaption {
    margin: 0;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    line-height: 1.45;
  }

  .field-error {
    color: var(--accent-red);
  }

  .field-help code {
    font-family: var(--font-mono);
  }

  .suggestions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-2);
  }

  .qr {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
    margin: 0;
  }

  .qr svg {
    width: 220px;
    height: 220px;
  }
</style>

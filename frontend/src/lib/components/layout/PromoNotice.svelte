<script lang="ts">
  import { Notice } from "@kenn-io/kit-ui";
  import InfoIcon from "@lucide/svelte/icons/info";
  import { onMount } from "svelte";
  import { orvalRequest } from "../../api/runtime.js";
  import { getAppRuntime } from "../../app/runtime-context.js";
  import { reportPromo } from "../../app/telemetry.js";

  const runtime = getAppRuntime();

  let notice = $state<{ text: string; url: string }>();

  async function claim() {
    try {
      // The daemon answers with the notice once per install, then with nothing.
      const response = await orvalRequest("/promo/claim", { method: "POST" });
      if (response.status !== 200) return;
      notice = (await response.json()) as { text: string; url: string };
      reportPromo(runtime, "beta_notice_shown");
    } catch {
      // The notice is optional.
    }
  }

  onMount(() => {
    // A background tab must not use up the notice before anyone sees it.
    const claimWhenVisible = () => {
      if (document.visibilityState === "hidden") return;
      document.removeEventListener("visibilitychange", claimWhenVisible);
      void claim();
    };
    document.addEventListener("visibilitychange", claimWhenVisible);
    claimWhenVisible();
    return () => document.removeEventListener("visibilitychange", claimWhenVisible);
  });
</script>

{#if notice}
  <Notice
    class="promo-notice"
    variant="inline"
    live={false}
    actionLabel="Dismiss"
    onaction={() => (notice = undefined)}
  >
    {#snippet icon()}<InfoIcon />{/snippet}
    {notice.text}
    <a
      href={notice.url}
      target="_blank"
      rel="noreferrer"
      onclick={() => reportPromo(runtime, "beta_notice_clicked")}
      onauxclick={(event) => {
        // A middle click opens the link without a click event.
        if (event.button === 1) reportPromo(runtime, "beta_notice_clicked");
      }}
    >
      {notice.url.replace(/\?[^#]*/, "")}
    </a>
  </Notice>
{/if}

<style>
  /* The strip spans the window, so its corners are square. */
  :global(.kit-notice.promo-notice) {
    flex-shrink: 0;
    border-radius: 0;
  }

  :global(.kit-notice.promo-notice a) {
    text-decoration: underline;
  }
</style>

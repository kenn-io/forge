<script module lang="ts">
  import { createMarkdownRenderer } from "@kenn-io/kit-ui/utils/markdown";
  import { mermaidCodeFence } from "@kenn-io/kit-ui/utils/markdown-mermaid";
  import { normalizeRenderedVideos } from "../../utils/markdown.js";

  // Reviews quote placeholders and generics such as <ref> or Vec<u8>, which kit keeps as text.
  const kit = createMarkdownRenderer({ codeFence: mermaidCodeFence });
  // kit leaves a raw <video> to autoplay without controls.
  const renderer = { ...kit, render: async (raw: string) => normalizeRenderedVideos(await kit.render(raw)) };
</script>

<script lang="ts">
  import { LoadError, Markdown } from "@kenn-io/kit-ui";
  import { getStores } from "../../context.js";
  import { isTerminalStatus } from "../../utils/roborev-panel.js";
  interface Props {
    /** Review markdown to render instead of the selected local review. */
    output?: string;
  }
  let { output: givenOutput }: Props = $props();
  const stores = getStores();

  const loadFailure = $derived(
    givenOutput === undefined ? stores.roborevReview?.getError() : undefined,
  );

  // A failed or canceled job has no review either, and never will.
  const jobFinished = $derived(
    isTerminalStatus(stores.roborevReview?.getSelectedJob()?.status ?? ""),
  );

  const output = $derived(givenOutput ?? stores.roborevReview?.getOutput() ?? "");
</script>

{#if loadFailure}
  <LoadError {...loadFailure} onretry={() => stores.roborevReview?.retryLoad()} />
{:else if givenOutput === undefined && stores.roborevReview?.isLoading()}
  <div class="review-loading">Loading review...</div>
{:else if givenOutput === undefined && stores.roborevReview?.isReviewNotFound() && !jobFinished}
  <div class="review-pending">
    Review in progress...
  </div>
{:else if output}
  <div class="review-content">
    <!-- markdown-body carries the app's image expansion and theme rules. -->
    <!-- Keyed so one review's body never shows while another's renders. -->
    {#key output}
      <Markdown source={output} {renderer} class="markdown-body" />
    {/key}
  </div>
{:else}
  <div class="review-empty">
    No review output available.
  </div>
{/if}

<style>
  .review-loading,
  .review-pending,
  .review-empty {
    padding: 24px;
    text-align: center;
    font-size: var(--font-size-md);
    color: var(--text-muted);
  }

  .review-content {
    padding: 16px 20px;
  }
</style>

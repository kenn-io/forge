<script lang="ts">
  import { Button } from "@kenn-io/kit-ui";
  import { getStores } from "../../context.js";

  const stores = getStores();

  function retryReview(): void {
    const jobId = stores.roborevReview?.getSelectedJobId();
    if (jobId !== undefined) stores.roborevReview?.loadReview(jobId);
  }
</script>

<div class="review-retry" role="alert">
  <p>{stores.roborevReview?.getError()}</p>
  <Button size="sm" onclick={retryReview} label="Try again" />
</div>

<style>
  .review-retry {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: center;
    gap: var(--space-2) var(--space-3);
    padding: 24px;
    text-align: center;
    font-size: var(--font-size-md);
    color: var(--text-muted);
  }

  .review-retry p {
    margin: 0;
  }
</style>

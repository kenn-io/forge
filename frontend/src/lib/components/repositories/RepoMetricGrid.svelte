<script lang="ts">
  import { Card } from "@kenn-io/kit-ui";
  import type { RepoMetric } from "./repoSummary.js";

  interface Props {
    metrics: RepoMetric[];
    compact?: boolean;
    strip?: boolean;
  }

  let { metrics, compact = false, strip = false }: Props = $props();
</script>

{#snippet metricGrid()}
  <div
    class={[
      "repo-metrics",
      {
        "repo-metrics--compact": compact,
        "repo-metrics--strip": strip,
      },
    ]}
    style:--metric-columns={metrics.length}
  >
    {#each metrics as metric (metric.label)}
      {#if metric.onclick}
        <button
          type="button"
          class={[
            "repo-metric",
            "repo-metric--action",
            `repo-metric--${metric.tone ?? "neutral"}`,
            { "repo-metric--active": metric.active },
          ]}
          title={metric.title}
          aria-pressed={metric.active !== undefined ? metric.active : undefined}
          onclick={metric.onclick}
        >
          <span class="repo-metric__value">{metric.value}</span>
          <span class="repo-metric__label">{metric.label}</span>
          {#if metric.detail}
            <span class="repo-metric__detail">{metric.detail}</span>
          {/if}
        </button>
      {:else}
        <div
          class={["repo-metric", `repo-metric--${metric.tone ?? "neutral"}`]}
          title={metric.title}
        >
          <span class="repo-metric__value">{metric.value}</span>
          <span class="repo-metric__label">{metric.label}</span>
          {#if metric.detail}
            <span class="repo-metric__detail">{metric.detail}</span>
          {/if}
        </div>
      {/if}
    {/each}
  </div>
{/snippet}

{#if strip}
  <Card level="raised" padding="none" class="repo-metrics-card">
    {@render metricGrid()}
  </Card>
{:else}
  {@render metricGrid()}
{/if}

<style>
  .repo-metrics {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(92px, 1fr));
    gap: 8px;
  }

  .repo-metrics--compact {
    grid-template-columns: repeat(var(--metric-columns, 5), minmax(54px, 1fr));
    gap: 0;
    border-top: 1px solid var(--border-muted);
    border-bottom: 1px solid var(--border-muted);
  }

  :global(.repo-metrics-card) {
    overflow: hidden;
  }

  .repo-metrics--strip {
    grid-template-columns: repeat(var(--metric-columns, 5), minmax(92px, 1fr));
    gap: 0;
  }

  .repo-metric {
    min-width: 0;
    padding: 10px 12px;
    border: 1px solid var(--border-default);
    border-radius: var(--radius-md);
    background: var(--bg-surface);
    text-align: left;
  }

  .repo-metrics--compact .repo-metric {
    display: grid;
    min-height: 44px;
    align-content: center;
    border: 0;
    border-radius: 0;
    background: transparent;
    padding: 6px;
    text-align: center;
  }

  .repo-metrics--strip .repo-metric {
    border: 0;
    border-radius: 0;
    background: transparent;
    padding: 14px 14px;
  }

  .repo-metric--action {
    cursor: pointer;
    font: inherit;
  }

  .repo-metric--action:hover {
    background: var(--bg-surface-hover);
  }

  .repo-metric--active {
    background: color-mix(in srgb, var(--accent-blue) 10%, var(--bg-surface));
  }

  .repo-metrics--compact .repo-metric:not(:last-child) {
    border-right: 1px solid var(--border-muted);
  }

  .repo-metrics--strip .repo-metric:not(:last-child) {
    border-right: 1px solid var(--border-muted);
  }

  .repo-metric__value {
    display: block;
    margin-bottom: 2px;
    color: var(--text-primary);
    font-size: var(--font-size-xl);
    font-weight: 700;
    line-height: 1;
  }

  .repo-metric__label {
    display: block;
    color: var(--text-secondary);
    font-size: var(--font-size-sm);
    line-height: 1.2;
  }

  .repo-metric__detail {
    display: block;
    margin-top: 2px;
    color: var(--text-muted);
    font-size: var(--font-size-xs);
    line-height: 1.15;
  }

  .repo-metrics--compact .repo-metric__label {
    min-height: 0;
  }

  .repo-metric--blue .repo-metric__value {
    color: var(--accent-blue);
  }

  .repo-metric--amber .repo-metric__value {
    color: var(--accent-amber);
  }

  .repo-metric--green .repo-metric__value {
    color: var(--accent-green);
  }

  .repo-metric--red .repo-metric__value {
    color: var(--accent-red);
  }

  @media (max-width: 760px) {
    .repo-metrics:not(.repo-metrics--strip) {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }

  @media (max-width: 640px) {
    .repo-metrics--strip {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }

    .repo-metrics--strip .repo-metric {
      border-bottom: 1px solid var(--border-muted);
    }

    .repo-metrics--strip .repo-metric:nth-child(2n) {
      border-right: 0;
    }
  }
</style>

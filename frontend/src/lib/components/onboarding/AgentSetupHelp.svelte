<script lang="ts">
  import { Button, Card, copyToClipboard } from "@kenn-io/kit-ui";
  import CheckIcon from "@lucide/svelte/icons/check";
  import CopyIcon from "@lucide/svelte/icons/copy";
  import { onDestroy } from "svelte";

  // The quick start linked from llms.txt holds the setup steps; keep the prompt to the outcome.
  const parts = [
    {
      text: "Help me set up Kenn Forge. Read https://forge.kenn.io/llms.txt, connect the code host and repositories I work on, then run ",
    },
    { code: "kenn-forge agent setup" },
    { text: " to connect my coding agents." },
  ];
  const prompt = parts.map((part) => ("code" in part ? `\`${part.code}\`` : part.text)).join("");

  const docs = [
    { label: "Quick start", href: "https://forge.kenn.io/docs/quickstart/" },
    { label: "Configuration", href: "https://forge.kenn.io/docs/configuration/" },
    { label: "MCP companion", href: "https://forge.kenn.io/docs/kenn-forge-mcp/" },
  ];

  let copyResult = $state<"" | "Copied" | "Copy failed">("");
  let resetTimer: ReturnType<typeof setTimeout> | undefined;
  let active = true;
  onDestroy(() => {
    active = false;
    clearTimeout(resetTimer);
  });

  async function copyPrompt(): Promise<void> {
    const ok = await copyToClipboard(prompt);
    if (!active) return;
    copyResult = ok ? "Copied" : "Copy failed";
    clearTimeout(resetTimer);
    if (ok)
      resetTimer = setTimeout(() => {
        copyResult = "";
      }, 1500);
  }
</script>

<Card class="agent-setup" title="Set up with your coding agent">
  <blockquote>
    {#each parts as part, index (index)}
      {#if "code" in part}<code>{part.code}</code>{:else}{part.text}{/if}
    {/each}
  </blockquote>
  <Button onclick={() => void copyPrompt()}>
    {#if copyResult === "Copied"}
      <CheckIcon size={14} aria-hidden="true" />
    {:else}
      <CopyIcon size={14} aria-hidden="true" />
    {/if}{copyResult || "Copy prompt"}
  </Button>
  <span class="kit-sr-only" role="status">{copyResult}</span>
</Card>
<nav aria-label="Forge documentation">
  <span>Docs</span>
  {#each docs as doc (doc.href)}<a href={doc.href} target="_blank" rel="noopener noreferrer">{doc.label}</a>{/each}
</nav>

<style>
  blockquote {
    margin: 0 0 var(--space-4);
    padding-left: var(--space-5);
    border-left: 1px solid var(--border-muted);
    color: color-mix(in srgb, var(--text-secondary) 50%, var(--text-muted));
    line-height: 1.5;
    overflow-wrap: anywhere;
  }
  :global(:root.dark) blockquote {
    color: color-mix(in srgb, var(--text-secondary) 75%, var(--text-primary));
  }
  code {
    font-family: var(--font-mono);
    font-size: var(--font-size-sm);
    white-space: nowrap;
  }
  nav {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--space-2) var(--space-4);
    font-size: var(--font-size-sm);
  }
  nav span {
    color: var(--text-muted);
  }
</style>

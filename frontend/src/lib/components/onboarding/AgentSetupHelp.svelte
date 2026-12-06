<script lang="ts">
  import { Button, Card, copyToClipboard } from "@kenn-io/kit-ui";
  import CheckIcon from "@lucide/svelte/icons/check";
  import CopyIcon from "@lucide/svelte/icons/copy";
  import { onDestroy } from "svelte";

  // The quick start linked from llms.txt holds the setup steps; keep the prompt to the outcome.
  const parts = [
    { text: "Help me set up Kenn Forge. Read https://forge.kenn.io/llms.txt, connect the code host and repositories I work on, then run " },
    { code: "kenn-forge agent setup" },
    { text: " to connect my coding agents." },
  ];
  const prompt = parts.map((part) => ("code" in part ? `\`${part.code}\`` : part.text)).join("");

  const docs = [
    { label: "Quick start", href: "https://forge.kenn.io/docs/quickstart/" },
    { label: "Configuration", href: "https://forge.kenn.io/docs/configuration/" },
    { label: "MCP companion", href: "https://forge.kenn.io/docs/kenn-forge-mcp/" },
  ];

  let copied = $state(false);
  let resetTimer: ReturnType<typeof setTimeout> | undefined;
  onDestroy(() => clearTimeout(resetTimer));

  async function copyPrompt(): Promise<void> {
    if (!(await copyToClipboard(prompt))) return;
    copied = true;
    clearTimeout(resetTimer);
    resetTimer = setTimeout(() => { copied = false; }, 1500);
  }
</script>

<Card class="agent-setup" title="Set up with your coding agent">
  <p>{#each parts as part, index (index)}{#if "code" in part}<code>{part.code}</code>{:else}{part.text}{/if}{/each}</p>
  <Button onclick={() => void copyPrompt()}>
    {#if copied}<CheckIcon size={14} aria-hidden="true" />Copied{:else}<CopyIcon size={14} aria-hidden="true" />Copy prompt{/if}
  </Button>
</Card>
<nav aria-label="Forge documentation">
  <span>Docs</span>
  {#each docs as doc (doc.href)}<a href={doc.href} target="_blank" rel="noopener noreferrer">{doc.label}</a>{/each}
</nav>

<style>
  p { margin: 0 0 var(--space-4); color: var(--text-secondary); line-height: 1.5; overflow-wrap: anywhere; }
  code { font-family: var(--font-mono); font-size: var(--font-size-sm); white-space: nowrap; }
  nav { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--space-2) var(--space-4); font-size: var(--font-size-sm); }
  nav span { color: var(--text-muted); }
</style>

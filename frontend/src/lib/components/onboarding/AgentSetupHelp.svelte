<script lang="ts">
  import { CodeBlock } from "@kenn-io/kit-ui";

  // Every command, path, and URL here must exist in the published docs.
  const prompt = [
    "Help me set up Kenn Forge on this computer. Start by reading https://forge.kenn.io/llms.txt.",
    "Check whether the GitHub CLI (gh) or GitLab CLI (glab) is installed and signed in, and help me sign in to the host I use.",
    "Add the repositories I work on to ~/.kenn/forge/config.toml.",
    "Then run `kenn-forge agent setup` to install agent hooks and the Forge MCP server, and confirm with `kenn-forge agent setup --check`.",
  ].join(" ");

  const docs = [
    { label: "Quick start", href: "https://forge.kenn.io/docs/quickstart/" },
    { label: "Configuration", href: "https://forge.kenn.io/docs/configuration/" },
    { label: "MCP companion", href: "https://forge.kenn.io/docs/kenn-forge-mcp/" },
  ];
</script>

<div class="agent-setup">
  <CodeBlock code={prompt} title="Ask your coding agent to set up Forge" wrap wrapToggle={false} copyLabel="Copy prompt" />
  <nav aria-label="Forge documentation">
    <span>Docs</span>
    {#each docs as doc (doc.href)}<a href={doc.href} target="_blank" rel="noopener noreferrer">{doc.label}</a>{/each}
  </nav>
</div>

<style>
  .agent-setup { display: grid; gap: var(--space-3); min-width: 0; }
  nav { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--space-2) var(--space-4); font-size: var(--font-size-sm); }
  nav span { color: var(--text-muted); }
</style>

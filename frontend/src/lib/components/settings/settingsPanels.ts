export interface SettingsPanelMeta {
  id: string;
  label: string;
  title: string;
  group: string;
  description: string;
  /** Extra search-only terms; never rendered. */
  keywords: string;
}

export const SETTINGS_PANELS: SettingsPanelMeta[] = [
  {
    id: "settings-appearance",
    label: "Appearance",
    title: "Appearance",
    group: "General",
    description: "Color theme, contrast, and PR list layout on this device",
    keywords:
      "theme light dark system contrast e-reader eink e-ink color pr pull request list layout table rows navigation",
  },
  {
    id: "settings-keyboard",
    label: "Keyboard",
    title: "Keyboard",
    group: "General",
    description: "Browse, copy, and merge keys on this device",
    keywords: "keyboard shortcuts hotkeys keys navigation copy merge j k h l c m vim arrows",
  },
  {
    id: "settings-modes",
    label: "Visible modes",
    title: "Visible modes",
    group: "General",
    description: "Modes shown in the app header",
    keywords: "visible modes navigation tabs prs issues docs kata actions github workflows release dispatch",
  },
  {
    id: "settings-mobile",
    label: "Mobile app",
    title: "Mobile app",
    group: "General",
    description: "Connect the Android app by scanning a QR code",
    keywords: "android phone mobile app qr code scan connect server url address auth token tailscale",
  },
  {
    id: "settings-accounts",
    label: "Accounts",
    title: "Accounts",
    group: "Providers",
    description: "Provider accounts",
    keywords: "accounts github gitlab forgejo gitea sign in token",
  },
  {
    id: "settings-repositories",
    label: "Repositories",
    title: "Repositories",
    group: "Providers",
    description: "Tracked repositories and import tools",
    keywords: "repos repositories providers github gitlab forgejo gitea tangled import glob",
  },
  {
    id: "settings-sync",
    label: "Sync",
    title: "Sync",
    group: "Providers",
    description: "How often Forge syncs, airplane mode, and the hourly budget",
    keywords:
      "sync interval cadence frequency every minutes branch history retention days default branch commits restart airplane mode slow internet bandwidth relay offline network budget ceiling quota rate limit requests hourly",
  },
  {
    id: "settings-pull-requests",
    label: "Pull requests",
    title: "Pull request safeguards",
    group: "Workflow",
    description: "Merge safeguards for stacked branches",
    keywords: "pull requests merge stack stacked branches safety",
  },
  {
    id: "settings-detail",
    label: "Detail views",
    title: "Detail view performance",
    group: "Workflow",
    description: "Initial timeline rendering limit",
    keywords: "detail timeline entries events performance load full",
  },
  {
    id: "settings-activity",
    label: "Activity",
    title: "Activity feed defaults",
    group: "Workflow",
    description: "Default activity feed filters and notifications",
    keywords:
      "activity feed defaults filters time range horizon closed merged bots item event types comments reviews commits force pushes notifications polling slower off restart branch rollup",
  },
  {
    id: "settings-workspaces",
    label: "Workspaces",
    title: "Workspaces",
    group: "Workspace",
    description: "Workspace behavior, list indicators, terminal and ACP appearance",
    keywords:
      "workspace create pull request issue assign self assignee ownership branch names naming slug idle stop sessions hours adopt external outside agents agent status working approval input done lists activity terminal ACP harness chat appearance font size cursor scrollback ligatures retained sessions retention tmux rex multiplexer graphics",
  },
  {
    id: "settings-kata-projects",
    label: "Kata mappings",
    title: "Kata project mappings",
    group: "Workspace",
    description: "Kata project repository identity overrides",
    keywords: "kata projects repositories mappings workspaces daemon project uid",
  },
  {
    id: "settings-agents",
    label: "Workspace agents",
    title: "Workspace agents",
    group: "Workspace",
    description: "Agent commands available in workspaces",
    keywords: "workspace agents codex claude pi gemini opencode aider binary arguments",
  },
  {
    id: "settings-quick-actions",
    label: "Quick actions",
    title: "Workspace quick actions",
    group: "Workspace",
    description: "One-click agent launches with a preset prompt",
    keywords: "quick actions agent prompt launch workspace pull request issue rebase triage handoff",
  },
  {
    id: "settings-fleet",
    label: "Fleet federation",
    title: "Fleet federation",
    group: "Workspace",
    description: "Remote hosts and fleet membership",
    keywords: "fleet federation hub spokes https enrollment membership",
  },
  {
    id: "settings-search-by-meaning",
    label: "Search by meaning",
    title: "Search by meaning",
    group: "Advanced",
    description: "Find pull requests and issues by describing them",
    keywords: "search by meaning semantic embeddings local model ollama download palette describe",
  },
  {
    id: "settings-mcp",
    label: "MCP companion",
    title: "MCP companion",
    group: "Advanced",
    description: "Local MCP access for external clients",
    keywords: "mcp companion server streamable http endpoint agents clients cache port",
  },
];

import { providerDisplayLabel } from "../../api/provider-labels.js";

export interface RepoImportProvider {
  id: string;
  label: string;
  defaultHost: string;
  allowNestedOwner: boolean;
  ownerPatternPlaceholder: string;
}

export const defaultRepoImportProvider: RepoImportProvider = {
  id: "github",
  label: providerDisplayLabel("github"),
  defaultHost: "github.com",
  allowNestedOwner: false,
  ownerPatternPlaceholder: "owner/pattern",
};

export const repoImportProviders: RepoImportProvider[] = [
  defaultRepoImportProvider,
  {
    id: "gitlab",
    label: providerDisplayLabel("gitlab"),
    defaultHost: "gitlab.com",
    allowNestedOwner: true,
    ownerPatternPlaceholder: "group/subgroup/pattern",
  },
  {
    id: "forgejo",
    label: providerDisplayLabel("forgejo"),
    defaultHost: "codeberg.org",
    allowNestedOwner: false,
    ownerPatternPlaceholder: "owner/pattern",
  },
  {
    id: "gitea",
    label: providerDisplayLabel("gitea"),
    defaultHost: "gitea.com",
    allowNestedOwner: false,
    ownerPatternPlaceholder: "owner/pattern",
  },
  {
    id: "bitbucket",
    label: providerDisplayLabel("bitbucket"),
    defaultHost: "bitbucket.org",
    allowNestedOwner: false,
    ownerPatternPlaceholder: "workspace/pattern",
  },
  {
    id: "tangled",
    label: providerDisplayLabel("tangled"),
    defaultHost: "tangled.org",
    allowNestedOwner: false,
    ownerPatternPlaceholder: "handle/pattern",
  },
];

// Accounts are connected with a token. Bitbucket credentials are set in the
// config file, and Tangled is read without one.
export const accountProviders: RepoImportProvider[] = repoImportProviders.filter(
  (provider) => provider.id !== "bitbucket" && provider.id !== "tangled",
);

export function repoImportProvider(id: string): RepoImportProvider {
  return repoImportProviders.find((provider) => provider.id === id) ?? defaultRepoImportProvider;
}

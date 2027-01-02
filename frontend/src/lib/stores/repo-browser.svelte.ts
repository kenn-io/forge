import { visitSetting } from "./visit-setting.js";
import { Effect } from "effect";
import type { RepoBrowserBlob, RepoBrowserCommit, RepoBrowserRef, RepoBrowserTreeEntry } from "../api/types.js";
import {
  providerRouteParams,
  type ProviderRouteRef,
  providerHostRouteParams,
  providerUsesHostRoute,
} from "../api/provider-routes.js";
import { executeGeneratedApiRequest, type GeneratedApi } from "../api/generated-api.js";
import type { ApiProblemError, TransientTransportError } from "../api/effect-errors.js";
import type {
  RepoBrowserBlobResponse as GeneratedRepoBrowserBlobResponse,
  RepoBrowserCommitResponse as GeneratedRepoBrowserCommitResponse,
  RepoBrowserHistoryResponse as GeneratedRepoBrowserHistoryResponse,
  RepoBrowserLastChangedResponse as GeneratedRepoBrowserLastChangedResponse,
  RepoBrowserRefsResponse as GeneratedRepoBrowserRefsResponse,
  RepoBrowserTreeResponse as GeneratedRepoBrowserTreeResponse,
} from "../api/generated/models/index.js";
import { retryIdempotentRead } from "../api/retry-policy.js";
import type { DiffFileCategoryCounts, DiffFileCategoryFilter } from "../utils/diff-categories.js";
import { chooseRepoBrowserInitialPath } from "../utils/repo-browser-path.js";
import {
  buildSourceBrowserFileEntries,
  countSourceBrowserFileEntriesByCategory,
  filterSourceBrowserFileEntriesByCategory,
  type SourceBrowserFileEntry,
} from "../utils/source-browser-files.js";
import {
  RepoBrowserWorkflow,
  type RepoBrowserOwner,
  type RepoBrowserWorkflowService,
} from "./repo-browser-workflow.js";

export type RepoBrowserViewMode = "source" | "preview";

type RepoBrowserRefsResponse = GeneratedRepoBrowserRefsResponse;
type RepoBrowserTreeResponse = GeneratedRepoBrowserTreeResponse;
type RepoBrowserBlobResponse = GeneratedRepoBrowserBlobResponse;
type RepoBrowserHistoryResponse = GeneratedRepoBrowserHistoryResponse;
type RepoBrowserLastChangedResponse = GeneratedRepoBrowserLastChangedResponse;
type RepoBrowserCommitResponse = GeneratedRepoBrowserCommitResponse;
type MissingRequestedPathBehavior = "fallback" | "retain";
type RepoBrowserPathKind = "file" | "directory" | "unavailable" | "missing";
type RepoBrowserPathSnapshot = {
  selectedPath: string | null;
  blob: RepoBrowserBlob | null;
  fileHistory: RepoBrowserCommit[];
  fileHistoryHasMore: boolean;
  selectedCommit: RepoBrowserCommit | null;
};

const viewModeStorageKey = "repo-browser-view-mode";
const lastChangedBatchSize = 250;
const validViewModes: RepoBrowserViewMode[] = ["source", "preview"];
let nextRepoBrowserOwner = 0;

function createRepoBrowserOwner(): RepoBrowserOwner {
  nextRepoBrowserOwner += 1;
  return `repo-browser:${nextRepoBrowserOwner}`;
}

const viewModeSetting = visitSetting<RepoBrowserViewMode>(viewModeStorageKey, "source", {
  parse: (text) => (isRepoBrowserViewMode(text) ? text : undefined),
  format: (value) => value,
});

function isRepoBrowserViewMode(value: string): value is RepoBrowserViewMode {
  return validViewModes.some((mode) => mode === value);
}

function readErrorMessage(error: ApiProblemError | TransientTransportError, fallback: string): string {
  if (error._tag === "ApiProblemError") {
    return error.problem.detail ?? error.problem.title ?? fallback;
  }
  return "Could not reach Kenn Forge";
}

function normalizeRepoBrowserTreePath(path: string): string {
  return path.replace(/^\/+|\/+$/g, "");
}

export function createRepoBrowserStore() {
  let activeOwner = createRepoBrowserOwner();
  let repo = $state<ProviderRouteRef | null>(null);
  let refs = $state.raw<RepoBrowserRef[]>([]);
  let refsTruncated = $state(false);
  let defaultRef = $state<RepoBrowserRef | null>(null);
  let selectedRef = $state<RepoBrowserRef | null>(null);
  let tree = $state.raw<RepoBrowserTreeEntry[]>([]);
  let treeTruncated = $state(false);
  let webURL = $state<string | null>(null);
  let lastChanged = $state.raw<Record<string, RepoBrowserCommit>>({});
  let treePathSet = new Set<string>();
  let loadedLastChangedPaths = new Set<string>();
  let inFlightLastChangedPaths = new Set<string>();
  let lastChangedTreeVersion = 0;
  let selectedPath = $state<string | null>(null);
  let blob = $state<RepoBrowserBlob | null>(null);
  let fileHistory = $state.raw<RepoBrowserCommit[]>([]);
  let fileHistoryHasMore = $state(false);
  let fileHistoryLoadingMore = $state(false);
  let fileHistoryError = $state<string | null>(null);
  let selectedCommit = $state<RepoBrowserCommit | null>(null);
  let lastUsablePathState: RepoBrowserPathSnapshot | null = null;
  let fileCategoryFilter = $state<DiffFileCategoryFilter>("all");
  let viewMode = $state<RepoBrowserViewMode>(viewModeSetting.value);
  let loading = $state(false);
  let refsLoading = $state(false);
  let refsError = $state<string | null>(null);
  let blobLoading = $state(false);
  let error = $state<string | null>(null);

  const fileEntries = $derived(buildSourceBrowserFileEntries(tree));
  const visibleFileEntries = $derived(filterSourceBrowserFileEntriesByCategory(fileEntries, fileCategoryFilter));
  const fileCategoryCounts = $derived(countSourceBrowserFileEntriesByCategory(fileEntries));

  function active(owner: RepoBrowserOwner): Effect.Effect<void> {
    return Effect.suspend(() => (owner === activeOwner ? Effect.void : Effect.interrupt));
  }

  function queryFor(ref: ProviderRouteRef, selected: RepoBrowserRef | null = selectedRef) {
    return {
      repo_path: ref.repoPath,
      ...(selected && {
        ref_type: selected.type,
        ...(selected.name ? { ref_name: selected.name } : {}),
      }),
      ...(selected?.sha ? { ref_sha: selected.sha } : {}),
    };
  }

  function treeContentQueryRef(): RepoBrowserRef | null {
    if (!selectedRef) return null;
    if (!selectedRef.sha) return selectedRef;
    return {
      type: "commit",
      name: "",
      sha: selectedRef.sha,
      stale: false,
    };
  }

  function setTreeEntries(entries: RepoBrowserTreeEntry[]): void {
    tree = entries;
    // The server rejects a whole last-changed batch that names an unavailable file.
    treePathSet = new Set(entries.filter((entry) => entry.type !== "unavailable").map((entry) => entry.path));
    loadedLastChangedPaths = new Set();
    inFlightLastChangedPaths = new Set();
    lastChangedTreeVersion += 1;
    lastChanged = {};
  }

  function requestRefs(target: ProviderRouteRef) {
    return executeGeneratedApiRequest("GET repository refs", (client, signal) =>
      providerUsesHostRoute(target)
        ? client.RepositoriesService.listRepoBrowserRefsOnHost(
            { ...providerHostRouteParams(target) },
            { repo_path: target.repoPath },
            { signal },
          )
        : client.RepositoriesService.listRepoBrowserRefs(
            { ...providerRouteParams(target) },
            { repo_path: target.repoPath },
            { signal },
          ),
    ).pipe(retryIdempotentRead);
  }

  // Lists branches and tags fetched since the page loaded. The shown ref, tree,
  // and file stay as they are, and a failure keeps the list already there.
  function reloadRefs(owner: RepoBrowserOwner) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      yield* active(owner);
      const target = repo;
      if (!target || refsLoading) return;
      yield* workflow.refs(
        owner,
        requestRefs(target).pipe(
          Effect.match({
            onFailure: (failure) => {
              refsError = readErrorMessage(failure, "failed to load repository refs");
            },
            onSuccess: (response: RepoBrowserRefsResponse) => {
              refs = response.refs ?? [];
              refsTruncated = Boolean(response.truncated);
              defaultRef = response.default_ref;
              refsError = null;
            },
          }),
        ),
      );
    });
  }

  function loadRepo(
    owner: RepoBrowserOwner,
    nextRepo: ProviderRouteRef,
    initial?: { ref?: RepoBrowserRef; path?: string | null },
  ) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      const explicitRef = initial?.ref;
      const canLoadTreeConcurrently =
        explicitRef !== undefined && (explicitRef.type === "commit" || Boolean(explicitRef.sha));
      const refsRequest = requestRefs(nextRepo);
      const treeRequest = loadTree(workflow, owner, initial?.path ?? null, initial?.path ? "retain" : "fallback").pipe(
        Effect.catch((failure) =>
          active(owner).pipe(
            Effect.andThen(
              Effect.sync(() => {
                error = readErrorMessage(failure, "failed to load repository tree");
                clearTreeData();
              }),
            ),
          ),
        ),
      );
      const loadBody = canLoadTreeConcurrently
        ? Effect.all(
            [
              refsRequest.pipe(
                Effect.tap((response: RepoBrowserRefsResponse) =>
                  active(owner).pipe(
                    Effect.andThen(
                      Effect.sync(() => {
                        refs = response.refs ?? [];
                        refsTruncated = Boolean(response.truncated);
                        defaultRef = response.default_ref;
                        refsLoading = false;
                        refsError = null;
                      }),
                    ),
                  ),
                ),
                Effect.catch((failure) =>
                  active(owner).pipe(
                    Effect.andThen(
                      Effect.sync(() => {
                        const message = readErrorMessage(failure, "failed to load repository refs");
                        refsLoading = false;
                        refsError = message;
                        if (tree.length === 0 && !blob && !error) {
                          error = message;
                        }
                      }),
                    ),
                  ),
                ),
              ),
              treeRequest.pipe(
                Effect.tap(() =>
                  active(owner).pipe(
                    Effect.andThen(
                      Effect.sync(() => {
                        loading = false;
                      }),
                    ),
                  ),
                ),
              ),
            ],
            { concurrency: "unbounded", discard: true },
          )
        : refsRequest.pipe(
            Effect.tap((response: RepoBrowserRefsResponse) =>
              active(owner).pipe(
                Effect.andThen(
                  Effect.sync(() => {
                    applyRefs(response, explicitRef);
                    refsLoading = false;
                  }),
                ),
              ),
            ),
            Effect.andThen(treeRequest),
          );
      return yield* workflow.repo(
        owner,
        active(owner)
          .pipe(
            Effect.andThen(
              Effect.sync(() => {
                repo = nextRepo;
                loading = true;
                refsLoading = true;
                refsError = null;
                error = null;
                clearRepoData();
                if (canLoadTreeConcurrently) {
                  selectedRef = explicitRef;
                }
              }),
            ),
          )
          .pipe(
            Effect.andThen(loadBody),
            Effect.tapError((failure) =>
              active(owner).pipe(
                Effect.andThen(
                  Effect.sync(() => {
                    const message = readErrorMessage(failure, "failed to load repository refs");
                    error = message;
                    refsError = message;
                    clearRepoData();
                    loading = false;
                    refsLoading = false;
                  }),
                ),
              ),
            ),
            Effect.tap(() =>
              active(owner).pipe(
                Effect.andThen(
                  Effect.sync(() => {
                    loading = false;
                    refsLoading = false;
                  }),
                ),
              ),
            ),
          ),
      );
    });
  }

  function applyRefs(response: RepoBrowserRefsResponse, requestedRef?: RepoBrowserRef | undefined): void {
    refs = response.refs ?? [];
    refsTruncated = Boolean(response.truncated);
    defaultRef = response.default_ref;
    selectedRef = chooseSelectedRef(requestedRef);
  }

  function chooseSelectedRef(requestedRef?: RepoBrowserRef | undefined): RepoBrowserRef | null {
    if (requestedRef) {
      if (!requestedRef.sha && requestedRef.type !== "commit") {
        const resolved = refs.find(
          (candidate) => candidate.type === requestedRef.type && candidate.name === requestedRef.name,
        );
        if (resolved) return resolved;
      }
      return requestedRef;
    }
    return defaultRef ?? refs[0] ?? null;
  }

  function loadTree(
    workflow: RepoBrowserWorkflowService,
    owner: RepoBrowserOwner,
    requestedPath: string | null = null,
    missingPathBehavior: MissingRequestedPathBehavior = "fallback",
  ) {
    return workflow.tree(
      owner,
      Effect.suspend(() => {
        const ref = repo;
        const requestedRef = selectedRef;
        if (!ref || !requestedRef) return Effect.void;
        return executeGeneratedApiRequest("GET repository tree", (client, signal) =>
          providerUsesHostRoute(ref)
            ? client.RepositoriesService.listRepoBrowserTreeOnHost(
                { ...providerHostRouteParams(ref) },
                queryFor(ref, requestedRef),
                { signal },
              )
            : client.RepositoriesService.listRepoBrowserTree(
                { ...providerRouteParams(ref) },
                queryFor(ref, requestedRef),
                { signal },
              ),
        ).pipe(
          retryIdempotentRead,
          Effect.tap(() => active(owner)),
          Effect.flatMap((payload: RepoBrowserTreeResponse) =>
            Effect.sync(() => {
              selectedRef = payload.ref ?? requestedRef;
              setTreeEntries(payload.entries ?? []);
              treeTruncated = payload.truncated;
              webURL = payload.web_url;
              const requestedPathKind = requestedPath ? repoBrowserPathKind(requestedPath) : "missing";
              const requestedPathExists =
                requestedPathKind !== "missing" ||
                (Boolean(requestedPath) && treeTruncated && missingPathBehavior === "retain");
              return requestedPathExists || !requestedPath || missingPathBehavior === "fallback"
                ? requestedPathExists
                  ? requestedPath
                  : chooseRepoBrowserInitialPath(tree)
                : null;
            }),
          ),
          Effect.flatMap((firstPath) => {
            if (firstPath) {
              return workflow.initialPath(
                owner,
                selectPathProgram(owner, firstPath).pipe(
                  Effect.catch((failure) =>
                    active(owner).pipe(Effect.andThen(Effect.sync(() => applyPathFailure(failure)))),
                  ),
                ),
              );
            }
            return Effect.sync(() => {
              if (requestedPath && missingPathBehavior === "retain") {
                selectedPath = requestedPath;
                blob = null;
                fileHistory = [];
                fileHistoryHasMore = false;
                fileHistoryLoadingMore = false;
                fileHistoryError = null;
                selectedCommit = null;
                error = `Path not found: ${requestedPath}`;
                return;
              }
              selectedPath = null;
              blob = null;
              fileHistory = [];
              fileHistoryHasMore = false;
              fileHistoryLoadingMore = false;
              fileHistoryError = null;
              selectedCommit = null;
              rememberUsablePathState();
            });
          }),
        );
      }),
    );
  }

  function loadLastChanged(
    owner: RepoBrowserOwner,
    requestedPaths: readonly string[],
  ): Effect.Effect<void, never, RepoBrowserWorkflow> {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      yield* active(owner);
      const ref = repo;
      const requestedRef = treeContentQueryRef();
      if (!ref || !requestedRef || tree.length === 0) return;

      const missing: string[] = [];
      const seen = new Set<string>();
      for (const path of requestedPaths) {
        if (!path || seen.has(path)) continue;
        seen.add(path);
        if (!treePathSet.has(path) || loadedLastChangedPaths.has(path)) continue;
        missing.push(path);
      }
      if (missing.length === 0) return;
      if (missing.every((path) => inFlightLastChangedPaths.has(path))) return;

      const treeVersion = lastChangedTreeVersion;
      const batchSet = new Set(missing);
      const batches: string[][] = [];
      for (let offset = 0; offset < missing.length; offset += lastChangedBatchSize) {
        batches.push(missing.slice(offset, offset + lastChangedBatchSize));
      }

      yield* Effect.uninterruptible(
        Effect.sync(() => {
          inFlightLastChangedPaths = batchSet;
        }).pipe(
          Effect.andThen(
            workflow.startMetadata(
              owner,
              Effect.forEach(
                batches,
                (batch) =>
                  executeGeneratedApiRequest("GET repository last-changed metadata", (client, signal) =>
                    providerUsesHostRoute(ref)
                      ? client.RepositoriesService.getRepoBrowserLastChangedOnHost(
                          { ...providerHostRouteParams(ref) },
                          {
                            ...queryFor(ref, requestedRef),
                            path: batch,
                          },
                          { signal },
                        )
                      : client.RepositoriesService.getRepoBrowserLastChanged(
                          { ...providerRouteParams(ref) },
                          {
                            ...queryFor(ref, requestedRef),
                            path: batch,
                          },
                          { signal },
                        ),
                  ).pipe(
                    retryIdempotentRead,
                    Effect.tap(() => active(owner)),
                    Effect.tap((response: RepoBrowserLastChangedResponse) =>
                      Effect.sync(() => {
                        if (!selectedRef || lastChangedTreeVersion !== treeVersion) return;
                        for (const path of batch) {
                          loadedLastChangedPaths.add(path);
                        }
                        const incoming = response.commits ?? {};
                        if (Object.keys(incoming).length > 0) {
                          lastChanged = { ...lastChanged, ...incoming };
                        }
                      }),
                    ),
                  ),
                { concurrency: 1, discard: true },
              ).pipe(
                Effect.ensuring(
                  Effect.sync(() => {
                    if (inFlightLastChangedPaths === batchSet) {
                      inFlightLastChangedPaths = new Set();
                    }
                  }),
                ),
              ),
            ),
          ),
        ),
      );
    });
  }

  function selectRef(owner: RepoBrowserOwner, ref: RepoBrowserRef) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      return yield* active(owner).pipe(
        Effect.andThen(
          Effect.suspend(() => {
            const previousPathState = blobLoading && lastUsablePathState ? lastUsablePathState : currentPathState();
            const previousState = {
              selectedRef,
              tree,
              treeTruncated,
              lastChanged,
              treePathSet: new Set(treePathSet),
              loadedLastChangedPaths: new Set(loadedLastChangedPaths),
              error,
              ...previousPathState,
            };
            selectedRef = ref;
            loading = true;
            error = null;
            clearTreeData();
            return loadTree(workflow, owner, previousState.selectedPath).pipe(
              Effect.as(true),
              Effect.catch(() =>
                active(owner).pipe(
                  Effect.andThen(
                    Effect.sync(() => {
                      ({
                        selectedRef,
                        tree,
                        treeTruncated,
                        lastChanged,
                        treePathSet,
                        loadedLastChangedPaths,
                        error,
                        selectedPath,
                        blob,
                        fileHistory,
                        fileHistoryHasMore,
                        selectedCommit,
                      } = previousState);
                      fileHistoryLoadingMore = false;
                      fileHistoryError = null;
                      inFlightLastChangedPaths = new Set();
                      lastChangedTreeVersion += 1;
                      blobLoading = false;
                      rememberUsablePathState();
                      return false;
                    }),
                  ),
                ),
              ),
              Effect.tap(() => active(owner).pipe(Effect.andThen(Effect.sync(() => (loading = false))))),
            );
          }),
        ),
      );
    });
  }

  function selectPath(owner: RepoBrowserOwner, path: string) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      return yield* workflow
        .path(owner, selectPathProgram(owner, path))
        .pipe(
          Effect.catch((failure) => active(owner).pipe(Effect.andThen(Effect.sync(() => applyPathFailure(failure))))),
        );
    });
  }

  function applyPathFailure(failure: ApiProblemError | TransientTransportError): void {
    error = readErrorMessage(failure, "failed to load repository path");
    blob = null;
    fileHistory = [];
    fileHistoryHasMore = false;
    fileHistoryLoadingMore = false;
    fileHistoryError = null;
    selectedCommit = null;
    blobLoading = false;
  }

  function selectPathProgram(
    owner: RepoBrowserOwner,
    path: string,
  ): Effect.Effect<void, ApiProblemError | TransientTransportError, GeneratedApi> {
    return active(owner).pipe(
      Effect.andThen(
        Effect.suspend(() => {
          const ref = repo;
          const requestedRef = treeContentQueryRef();
          if (!ref || !requestedRef) return Effect.void;
          selectedPath = path;
          const pathKind = repoBrowserPathKind(path);
          blobLoading = pathKind !== "directory" && pathKind !== "unavailable";
          error = null;
          blob = null;
          fileHistory = [];
          fileHistoryHasMore = false;
          fileHistoryLoadingMore = false;
          fileHistoryError = null;
          selectedCommit = null;
          if (pathKind === "directory") {
            rememberUsablePathState();
            return Effect.void;
          }
          if (pathKind === "unavailable") {
            error = "File name is not valid UTF-8, so this file cannot be opened";
            return Effect.void;
          }
          const query = {
            ...queryFor(ref, requestedRef),
            path,
          };
          return Effect.all(
            {
              blobResponse: executeGeneratedApiRequest("GET repository blob", (client, signal) =>
                providerUsesHostRoute(ref)
                  ? client.RepositoriesService.getRepoBrowserBlobOnHost({ ...providerHostRouteParams(ref) }, query, {
                      signal,
                    })
                  : client.RepositoriesService.getRepoBrowserBlob({ ...providerRouteParams(ref) }, query, { signal }),
              ).pipe(retryIdempotentRead),
              historyResponse: executeGeneratedApiRequest("GET repository file history", (client, signal) =>
                providerUsesHostRoute(ref)
                  ? client.RepositoriesService.getRepoBrowserHistoryOnHost({ ...providerHostRouteParams(ref) }, query, {
                      signal,
                    })
                  : client.RepositoriesService.getRepoBrowserHistory({ ...providerRouteParams(ref) }, query, {
                      signal,
                    }),
              ).pipe(retryIdempotentRead),
            },
            { concurrency: "unbounded" },
          ).pipe(
            Effect.tap(() => active(owner)),
            Effect.tap(
              ({
                blobResponse,
                historyResponse,
              }: {
                blobResponse: RepoBrowserBlobResponse;
                historyResponse: RepoBrowserHistoryResponse;
              }) =>
                Effect.sync(() => {
                  blob = blobResponse.blob;
                  fileHistory = historyResponse.commits ?? [];
                  fileHistoryHasMore = Boolean(historyResponse.has_more);
                  fileHistoryLoadingMore = false;
                  fileHistoryError = null;
                  selectedCommit = fileHistory[0] ?? null;
                  blobLoading = false;
                  rememberUsablePathState();
                }),
            ),
          );
        }),
      ),
    );
  }

  function repoBrowserPathKind(path: string): RepoBrowserPathKind {
    const normalized = normalizeRepoBrowserTreePath(path);
    if (!normalized) return "missing";
    const entry = tree.find((candidate) => normalizeRepoBrowserTreePath(candidate.path) === normalized);
    if (entry?.type === "unavailable") return "unavailable";
    if (entry) return isRepoBrowserFileEntry(entry) ? "file" : "directory";
    if (tree.some((candidate) => normalizeRepoBrowserTreePath(candidate.path).startsWith(`${normalized}/`))) {
      return "directory";
    }
    return "missing";
  }

  function isRepoBrowserFileEntry(entry: RepoBrowserTreeEntry): boolean {
    return entry.type === "blob" || entry.type === "file";
  }

  function selectCommit(owner: RepoBrowserOwner, sha: string) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      return yield* workflow
        .commit(
          owner,
          active(owner).pipe(
            Effect.andThen(
              Effect.suspend(() => {
                const ref = repo;
                const requestedRef = treeContentQueryRef();
                const path = selectedPath;
                if (!ref || !requestedRef || !path) return Effect.void;
                selectedCommit = null;
                error = null;
                return executeGeneratedApiRequest("GET repository commit", (client, signal) =>
                  providerUsesHostRoute(ref)
                    ? client.RepositoriesService.getRepoBrowserCommitOnHost(
                        { ...providerHostRouteParams(ref) },
                        {
                          ...queryFor(ref, requestedRef),
                          path,
                          sha,
                        },
                        { signal },
                      )
                    : client.RepositoriesService.getRepoBrowserCommit(
                        { ...providerRouteParams(ref) },
                        {
                          ...queryFor(ref, requestedRef),
                          path,
                          sha,
                        },
                        { signal },
                      ),
                ).pipe(
                  retryIdempotentRead,
                  Effect.tap(() => active(owner)),
                  Effect.tap((response: RepoBrowserCommitResponse) =>
                    Effect.sync(() => {
                      selectedCommit = response.commit;
                      rememberUsablePathState();
                    }),
                  ),
                );
              }),
            ),
          ),
        )
        .pipe(
          Effect.catch((failure) =>
            active(owner).pipe(
              Effect.andThen(
                Effect.sync(() => {
                  error = readErrorMessage(failure, "failed to load repository commit");
                  selectedCommit = null;
                }),
              ),
            ),
          ),
        );
    });
  }

  function loadMoreHistory(owner: RepoBrowserOwner) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      yield* active(owner);
      const ref = repo;
      const requestedRef = treeContentQueryRef();
      const path = selectedPath;
      if (!ref || !requestedRef || !path || !fileHistoryHasMore || fileHistoryLoadingMore) return;
      const offset = fileHistory.length;
      fileHistoryLoadingMore = true;
      fileHistoryError = null;
      const query = {
        ...queryFor(ref, requestedRef),
        path,
        offset,
      };
      yield* workflow
        .historyMore(
          owner,
          executeGeneratedApiRequest("GET repository file history page", (client, signal) =>
            providerUsesHostRoute(ref)
              ? client.RepositoriesService.getRepoBrowserHistoryOnHost({ ...providerHostRouteParams(ref) }, query, {
                  signal,
                })
              : client.RepositoriesService.getRepoBrowserHistory({ ...providerRouteParams(ref) }, query, { signal }),
          ).pipe(
            retryIdempotentRead,
            Effect.tap(() => active(owner)),
            Effect.tap((response: RepoBrowserHistoryResponse) =>
              Effect.sync(() => {
                if (selectedPath !== path) return;
                const existing = new Set(fileHistory.map((commit) => commit.sha));
                const nextCommits = (response.commits ?? []).filter((commit) => !existing.has(commit.sha));
                fileHistory = [...fileHistory, ...nextCommits];
                fileHistoryHasMore = Boolean(response.has_more);
                fileHistoryLoadingMore = false;
                fileHistoryError = null;
                rememberUsablePathState();
              }),
            ),
          ),
        )
        .pipe(
          Effect.catch((failure) =>
            active(owner).pipe(
              Effect.andThen(
                Effect.sync(() => {
                  fileHistoryLoadingMore = false;
                  fileHistoryError = readErrorMessage(failure, "failed to load more file history");
                }),
              ),
            ),
          ),
        );
    });
  }

  function isPathGitLFS(owner: RepoBrowserOwner, path: string): Effect.Effect<boolean, never, RepoBrowserWorkflow> {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      yield* active(owner);
      const ref = repo;
      const requestedRef = treeContentQueryRef();
      if (!ref || !requestedRef || !path) return false;
      const query = {
        ...queryFor(ref, requestedRef),
        path,
      };
      const result = yield* workflow
        .probe(
          executeGeneratedApiRequest("GET repository blob metadata", (client, signal) =>
            providerUsesHostRoute(ref)
              ? client.RepositoriesService.getRepoBrowserBlobOnHost({ ...providerHostRouteParams(ref) }, query, {
                  signal,
                })
              : client.RepositoriesService.getRepoBrowserBlob({ ...providerRouteParams(ref) }, query, { signal }),
          ).pipe(
            retryIdempotentRead,
            Effect.tap(() => active(owner)),
            Effect.map((response: RepoBrowserBlobResponse) => Boolean(response.blob.git_lfs)),
          ),
        )
        .pipe(Effect.catch(() => Effect.succeed(false)));
      return result;
    });
  }

  function clearRepoData(): void {
    refs = [];
    refsTruncated = false;
    defaultRef = null;
    selectedRef = null;
    webURL = null;
    lastUsablePathState = null;
    clearTreeData();
  }

  function currentPathState(): RepoBrowserPathSnapshot {
    return { selectedPath, blob, fileHistory, fileHistoryHasMore, selectedCommit };
  }

  function rememberUsablePathState(): void {
    lastUsablePathState = currentPathState();
  }

  function clearTreeData(): void {
    setTreeEntries([]);
    treeTruncated = false;
    selectedPath = null;
    blob = null;
    fileHistory = [];
    fileHistoryHasMore = false;
    fileHistoryLoadingMore = false;
    fileHistoryError = null;
    selectedCommit = null;
    blobLoading = false;
  }

  function setFileCategoryFilter(filter: DiffFileCategoryFilter): void {
    fileCategoryFilter = filter;
  }

  function setViewMode(mode: RepoBrowserViewMode): void {
    viewMode = mode;
    viewModeSetting.set(mode);
  }

  const view = {
    getRepo: () => repo,
    getRefs: () => refs,
    isRefsTruncated: () => refsTruncated,
    getDefaultRef: () => defaultRef,
    getSelectedRef: () => selectedRef,
    getTree: () => tree,
    isTreeTruncated: () => treeTruncated,
    getLastChanged: () => lastChanged,
    getWebURL: () => webURL,
    getSelectedPath: () => selectedPath,
    getBlob: () => blob,
    getFileHistory: () => fileHistory,
    hasMoreFileHistory: () => fileHistoryHasMore,
    isFileHistoryLoadingMore: () => fileHistoryLoadingMore,
    getFileHistoryError: () => fileHistoryError,
    getSelectedCommit: () => selectedCommit,
    getFileEntries: (): SourceBrowserFileEntry[] => fileEntries,
    getVisibleFileEntries: (): SourceBrowserFileEntry[] => visibleFileEntries,
    getFileCategoryFilter: () => fileCategoryFilter,
    getFileCategoryCounts: (): DiffFileCategoryCounts => fileCategoryCounts,
    getViewMode: () => viewMode,
    isLoading: () => loading,
    isRefsLoading: () => refsLoading,
    getRefsError: () => refsError,
    isBlobLoading: () => blobLoading,
    getError: () => error,
    setFileCategoryFilter,
    setViewMode,
  };

  function mount() {
    activeOwner = createRepoBrowserOwner();
    const owner = activeOwner;
    return {
      ...view,
      loadRepo: (nextRepo: ProviderRouteRef, initial?: { ref?: RepoBrowserRef; path?: string | null }) =>
        loadRepo(owner, nextRepo, initial),
      reloadRefs: () => reloadRefs(owner),
      loadLastChanged: (paths: readonly string[]) => loadLastChanged(owner, paths),
      selectRef: (ref: RepoBrowserRef) => selectRef(owner, ref),
      selectPath: (path: string) => selectPath(owner, path),
      loadMoreHistory: () => loadMoreHistory(owner),
      isPathGitLFS: (path: string) => isPathGitLFS(owner, path),
      selectCommit: (sha: string) => selectCommit(owner, sha),
      stop: () => stop(owner),
    };
  }

  function stop(owner: RepoBrowserOwner) {
    return Effect.gen(function* () {
      const workflow = yield* RepoBrowserWorkflow;
      yield* workflow.stop(owner);
      if (owner !== activeOwner) return;
      yield* Effect.sync(() => {
        inFlightLastChangedPaths = new Set();
        loading = false;
        refsLoading = false;
        blobLoading = false;
        fileHistoryLoadingMore = false;
      });
    });
  }

  return { ...view, mount };
}

export type RepoBrowserStore = ReturnType<typeof createRepoBrowserStore>;

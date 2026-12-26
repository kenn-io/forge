import { Deferred, Effect } from "effect";
import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type { LaunchTarget, QuickAction, RuntimeSession } from "../api/types.js";
import type { AppRuntime } from "../app/runtime.js";
import { reportWorkspaceOpened, reportWorkspaceOpenError } from "../app/telemetry.js";
import type { WorkspaceDetail } from "../components/terminal/workspace-detail.js";
import type { WorkspaceRuntimeLaunchLeaf } from "../components/terminal/workspace-runtime-workflow.js";
import type { FleetSnapshotReads } from "../api/fleet-snapshot.js";
import {
  executeGeneratedApiRequest,
  executeOpaqueGeneratedApiRequest,
  type GeneratedApi,
} from "../api/generated-api.js";
import { ProblemCodes } from "../api/problems.js";
import { showFlash } from "./flash.svelte.js";

/** Unique key for a configured quick action (case-insensitive label + normalized agent). */
export function quickActionKey(action: Pick<QuickAction, "label" | "agent">): string {
  return `${action.label.trim().toLowerCase()}\0${action.agent.trim().toLowerCase()}`;
}

/** Labels shared by more than one quick action (lowercased, trimmed). */
export function sharedQuickActionLabels(actions: readonly Pick<QuickAction, "label">[]): Set<string> {
  const seen = new Set<string>();
  const shared = new Set<string>();
  for (const action of actions) {
    const label = action.label.trim().toLowerCase();
    if (label === "") continue;
    if (seen.has(label)) shared.add(label);
    seen.add(label);
  }
  return shared;
}

/** The agent target a quick action launches, when it is configured. */
export function quickActionTarget(
  action: Pick<QuickAction, "agent">,
  launchTargets: readonly LaunchTarget[],
): LaunchTarget | undefined {
  return launchTargets.find(
    (target) =>
      target.key === action.agent && (target.kind === "agent" || target.kind === "acp" || target.kind === "t3code"),
  );
}

/** Display name for a quick action's agent, falling back to its configured key. */
export function quickActionAgentLabel(
  action: Pick<QuickAction, "agent">,
  launchTargets: readonly LaunchTarget[],
): string {
  return quickActionTarget(action, launchTargets)?.label ?? action.agent;
}

/** What a menu shows beside a quick action: its agent, then why it cannot run, if anything. */
export function quickActionDetail(
  action: Pick<QuickAction, "agent">,
  launchTargets: readonly LaunchTarget[],
  disabledReason: string,
): string {
  const target = quickActionTarget(action, launchTargets);
  if (!disabledReason) return target?.label ?? action.agent;
  // The reason for an unknown agent already names it.
  return target ? `${target.label} · ${disabledReason}` : disabledReason;
}

/** Quick actions ordered by label, then by agent label, ignoring case. */
export function sortQuickActionsByLabel(
  actions: readonly QuickAction[],
  launchTargets: readonly LaunchTarget[] = [],
): QuickAction[] {
  return actions.toSorted((a, b) => {
    const byLabel = a.label.localeCompare(b.label, undefined, { sensitivity: "base" });
    if (byLabel !== 0) return byLabel;
    return quickActionAgentLabel(a, launchTargets).localeCompare(quickActionAgentLabel(b, launchTargets), undefined, {
      sensitivity: "base",
    });
  });
}

/**
 * Why a quick action cannot run right now, or "" when it can. launchTargets
 * describe this Forge, so a remote execution host validates its own agents.
 */
export function quickActionDisabledReason(
  action: QuickAction,
  launchTargets: readonly LaunchTarget[],
  remoteHost = false,
): string {
  if (remoteHost) return "";
  const target = quickActionTarget(action, launchTargets);
  if (!target) return `Agent "${action.agent}" is not configured`;
  if (!target.available) return target.disabled_reason || `Agent "${action.agent}" is not available`;
  return "";
}

// Choosing a quick action replaces the automatic session picker for this workspace.
// Entries are keyed by quickActionWorkspaceKey.
export const quickActionWorkspaces = new SvelteSet<string>();

// Keep the returned session until a workspace view presents it, including
// when the handoff finishes before that view mounts.
export const quickActionLaunches = new SvelteMap<
  string,
  {
    targetKey: string;
    session?: RuntimeSession;
    leaf?: WorkspaceRuntimeLaunchLeaf;
    explicitlyMovedSessionKeys?: Set<string>;
  }
>();

/** Identifies a workspace in quickActionWorkspaces; remote workspace IDs are only unique per host. */
export function quickActionWorkspaceKey(workspaceId: string, hostKey?: string): string {
  return hostKey ? `${hostKey}\0${workspaceId}` : workspaceId;
}

/** How one quick action launch ended. */
export type QuickActionOutcome =
  | { type: "started" }
  /** The agent may be running, but its prompt was not confirmed. */
  | { type: "unconfirmed"; reason: string; message: string }
  /**
   * workspaceUnusable: another machine reported the workspace gone or its
   * setup failed, so asking that machine for the item's workspace again can
   * recover where this launch could not.
   */
  | { type: "failed"; reason: string; message: string; workspaceUnusable?: "gone" | "setupFailed" };

// Launches for one workspace run one after another, in the order requested.
const launchQueues = new Map<string, Deferred.Deferred<void>>();

export function enqueueLaunch<A, R>(
  workspaceKey: string,
  launch: Effect.Effect<A, never, R>,
): Effect.Effect<A, never, R> {
  return Effect.gen(function* () {
    const previous = launchQueues.get(workspaceKey);
    const done = yield* Deferred.make<void>();
    launchQueues.set(workspaceKey, done);
    return yield* (previous ? Deferred.await(previous) : Effect.void).pipe(
      Effect.andThen(launch),
      Effect.ensuring(
        Effect.gen(function* () {
          yield* Deferred.succeed(done, undefined);
          if (launchQueues.get(workspaceKey) === done) launchQueues.delete(workspaceKey);
        }),
      ),
    );
  });
}

/**
 * Launches a quick action's agent in a workspace and delivers its prompt as
 * the initial message; the server waits for the workspace to become ready.
 * Another launch for the same workspace waits its turn instead of being
 * dropped. An open workspace can select the returned session immediately via
 * onLaunched; ordinary workspace runtime events reconcile it for other views.
 */
export function launchWorkspaceQuickAction(
  workspaceId: string,
  action: QuickAction,
  hostKey?: string,
  onLaunched?: (session: RuntimeSession) => void,
  leaf?: WorkspaceRuntimeLaunchLeaf,
) {
  const { workspaceKey, handoff } = quickActionHandoff(workspaceId, action, hostKey, onLaunched, leaf);
  return enqueueLaunch(workspaceKey, handoff);
}

/**
 * Sets up a workspace whose setup failed again, on the machine that owns it,
 * then launches the quick action there. The retry takes the workspace's place
 * in the launch queue, so launches still run in the order requested.
 */
export function retryWorkspaceQuickAction(
  workspaceId: string,
  action: QuickAction,
  hostKey?: string,
  leaf?: WorkspaceRuntimeLaunchLeaf,
) {
  const { workspaceKey, handoff } = quickActionHandoff(workspaceId, action, hostKey, undefined, leaf);
  const retry = (
    hostKey
      ? executeOpaqueGeneratedApiRequest<unknown>("POST retry workspace", (client, signal) =>
          hostKey.startsWith("devbox:")
            ? client.DevboxesService.retryDevboxWorkspace(
                { connectionId: hostKey.slice(7), id: workspaceId },
                { signal },
              )
            : client.FleetService.retryFleetWorkspace({ hostKey, id: workspaceId }, { signal }),
        )
      : executeGeneratedApiRequest("POST retry workspace", (client, signal) =>
          client.WorkspacesService.retryWorkspace({ id: workspaceId }, { signal }),
        )
  ).pipe(
    Effect.matchEffect({
      onFailure: (failure) => {
        // The server rejects a retry only when the workspace is no longer in
        // error, such as after an earlier queued launch retried it; launch
        // there as usual.
        if (failure._tag === "ApiProblemError" && failure.problem.status === 409) return handoff;
        const reason =
          failure._tag === "ApiProblemError"
            ? (failure.problem.detail ?? failure.problem.title ?? "could not retry its workspace")
            : "could not reach Kenn Forge";
        return Effect.succeed<QuickActionOutcome>({
          type: "failed",
          reason,
          message: `"${action.label}" could not start: ${reason}`,
        });
      },
      onSuccess: () => handoff,
    }),
  );
  return enqueueLaunch(workspaceKey, retry);
}

function quickActionHandoff(
  workspaceId: string,
  action: QuickAction,
  hostKey?: string,
  onLaunched?: (session: RuntimeSession) => void,
  leaf?: WorkspaceRuntimeLaunchLeaf,
) {
  const workspaceKey = quickActionWorkspaceKey(workspaceId, hostKey);
  quickActionWorkspaces.add(workspaceKey);
  const launch = { targetKey: action.agent, ...(leaf === undefined ? {} : { leaf }) };
  const body = {
    target_key: action.agent,
    message: action.prompt,
    ...(action.acp_options === undefined ? {} : { acp_options: { ...action.acp_options } }),
  };
  const handoff = Effect.sync(() => quickActionLaunches.set(workspaceKey, launch)).pipe(
    Effect.andThen(
      executeGeneratedApiRequest("POST workspace agent handoff", (client, signal) =>
        hostKey?.startsWith("devbox:")
          ? client.DevboxesService.launchDevboxHandoff({ connectionId: hostKey.slice(7), id: workspaceId }, body, {
              signal,
            })
          : hostKey
            ? client.FleetService.launchFleetWorkspaceAgentHandoff({ hostKey, id: workspaceId }, body, { signal })
            : client.WorkspacesService.launchWorkspaceAgentHandoff({ id: workspaceId }, body, { signal }),
      ),
    ),
    Effect.match({
      onSuccess: (result): QuickActionOutcome => {
        if (quickActionLaunches.get(workspaceKey) === launch) {
          quickActionLaunches.set(workspaceKey, { ...launch, session: result.session });
        }
        onLaunched?.(result.session);
        const state = result.initial_message.state;
        if (state === "delivered") return { type: "started" };
        return {
          type: "unconfirmed",
          reason: `the prompt delivery is ${state}`,
          message: `"${action.label}" launched, but the prompt delivery is ${state}.`,
        };
      },
      onFailure: (failure): QuickActionOutcome => {
        if (quickActionLaunches.get(workspaceKey) === launch) quickActionLaunches.delete(workspaceKey);
        if (failure._tag !== "ApiProblemError") {
          // The request itself failed. The server keeps running an accepted
          // handoff, so this is reported as unknown rather than as a failure.
          return {
            type: "unconfirmed",
            reason: "lost contact with Kenn Forge; check the workspace for the agent",
            message: `"${action.label}": lost contact with Kenn Forge; check the workspace for the agent.`,
          };
        }
        // A remote machine may have accepted the handoff before the link to it
        // broke, so a relay error is as unknown as a lost request.
        if (hostKey && failure.problem.code === ProblemCodes.upstreamError) {
          return {
            type: "unconfirmed",
            reason: "lost contact with the workspace's machine; check the workspace for the agent",
            message: `"${action.label}": lost contact with the workspace's machine; check the workspace for the agent.`,
          };
        }
        const detail = failure.problem.detail ?? failure.problem.title ?? "agent handoff failed";
        // A post-launch failure carries the live session: the agent is running
        // but did not get its prompt, which is a different situation from a
        // handoff that never started.
        const sessionKey = failure.problem.details?.["session_key"];
        if (typeof sessionKey === "string" && sessionKey !== "") {
          // "not_delivered" is the only definite outcome. Anything else means
          // the write may have happened, so sending the prompt again could
          // duplicate the instructions.
          return failure.problem.details?.["initial_message_state"] === "not_delivered"
            ? {
                type: "unconfirmed",
                reason: `the agent launched, but the prompt was not delivered: ${detail}`,
                message: `"${action.label}" launched its agent, but the prompt was not delivered: ${detail}`,
              }
            : {
                type: "unconfirmed",
                reason: `the agent launched, but prompt delivery is unconfirmed: ${detail}`,
                message: `"${action.label}" launched its agent, but prompt delivery is unconfirmed: ${detail}. Check the agent before sending the prompt again.`,
              };
        }
        const problem = failure.problem;
        const workspaceUnusable =
          hostKey === undefined
            ? undefined
            : problem.status === 404 && problem.code === ProblemCodes.workspaceNotFound
              ? ("gone" as const)
              : problem.status === 409 && problem.code === ProblemCodes.conflict
                ? ("setupFailed" as const)
                : undefined;
        return {
          type: "failed",
          reason: detail,
          message: `"${action.label}" could not start: ${detail}`,
          ...(workspaceUnusable ? { workspaceUnusable } : {}),
        };
      },
    }),
  );
  return { workspaceKey, handoff };
}

/**
 * Sends a quick action's prompt to a terminal agent that is already running.
 * The server types it, as it does a launch's first prompt, so the agent gets
 * the paste and then Enter. Nothing launches.
 */
export function sendQuickActionToSession(
  workspaceId: string,
  action: QuickAction,
  session: Pick<RuntimeSession, "key" | "label">,
  hostKey?: string,
) {
  // No target_key: a server that predates session_key refuses the request
  // instead of launching the action's agent.
  const body = { session_key: session.key, message: action.prompt };
  const send = executeGeneratedApiRequest("POST workspace agent handoff", (client, signal) =>
    hostKey?.startsWith("devbox:")
      ? client.DevboxesService.launchDevboxHandoff({ connectionId: hostKey.slice(7), id: workspaceId }, body, {
          signal,
        })
      : client.WorkspacesService.launchWorkspaceAgentHandoff({ id: workspaceId }, body, { signal }),
  ).pipe(
    Effect.match({
      onSuccess: (): QuickActionOutcome => ({ type: "started" }),
      onFailure: (failure): QuickActionOutcome => {
        if (failure._tag !== "ApiProblemError") {
          const reason = `lost contact with Kenn Forge; check ${session.label} before sending it again`;
          return { type: "unconfirmed", reason, message: `"${action.label}": ${reason}.` };
        }
        const reason = failure.problem.detail ?? failure.problem.title ?? "the prompt was not delivered";
        // A server or upstream error can come after the write began, so the
        // agent may still receive the prompt. Only a refusal is definite.
        if ((failure.problem.status ?? 0) >= 500) {
          return {
            type: "unconfirmed",
            reason,
            message: `"${action.label}" may not have reached ${session.label}: ${reason}. Check it before sending again.`,
          };
        }
        return {
          type: "failed",
          reason,
          message: `"${action.label}" was not sent to ${session.label}: ${reason}`,
        };
      },
    }),
  );
  // Prompts for one session arrive in the order chosen. They get their own
  // queue: behind the workspace's launches they could wait minutes.
  return enqueueLaunch(`${quickActionWorkspaceKey(workspaceId, hostKey)}\0session:${session.key}`, send);
}

/**
 * Sends a quick action to a running terminal agent and reports anything but
 * a clean send. onSent runs once the server has typed the prompt.
 */
export function runQuickActionInSession(
  runtime: AppRuntime,
  workspaceId: string,
  action: QuickAction,
  session: Pick<RuntimeSession, "key" | "label">,
  hostKey?: string,
  onSent?: () => void,
): void {
  runtime.runCommand(
    sendQuickActionToSession(workspaceId, action, session, hostKey).pipe(
      Effect.flatMap((outcome) =>
        Effect.sync(() => {
          if (outcome.type === "started") onSent?.();
          else if (outcome.type === "failed") showFlash(outcome.message, { tone: "danger" });
          else showFlash(outcome.message, { tone: "warning" });
        }),
      ),
    ),
    {
      operation: "send workspace quick action to session",
      safeContext: { workspaceId },
      onFailure: () => showFlash(`"${action.label}" was not sent to ${session.label}.`, { tone: "danger" }),
    },
  );
}

/** Runs a quick action in the background and reports anything but a clean start. */
export function runWorkspaceQuickAction(
  runtime: AppRuntime,
  workspaceId: string,
  itemType: WorkspaceDetail["item_type"] | undefined,
  action: QuickAction,
  hostKey?: string,
  onLaunched?: (session: RuntimeSession) => void,
  leaf?: WorkspaceRuntimeLaunchLeaf,
): void {
  reportQuickAction(
    runtime,
    workspaceId,
    itemType,
    action,
    launchWorkspaceQuickAction(workspaceId, action, hostKey, onLaunched, leaf),
  );
}

export function workspaceDeletionQuickActionReason(status: string | undefined): string | undefined {
  if (status === "deletion_failed") return "workspace deletion failed. Retry deletion from Workspaces";
  if (status === "deleting") return "its workspace is being deleted";
  return undefined;
}

/**
 * Starts a quick action in a workspace another machine returned for an item.
 * One whose setup failed is set up again first, as the item list does; one
 * being deleted never becomes ready, so it is refused at once.
 */
export function startReturnedWorkspaceQuickAction(
  workspace: { readonly id: string; readonly status?: string | undefined },
  action: QuickAction,
  hostKey: string,
  leaf?: WorkspaceRuntimeLaunchLeaf,
): ReturnType<typeof launchWorkspaceQuickAction> {
  const reason = workspaceDeletionQuickActionReason(workspace.status);
  if (reason) {
    return Effect.succeed({ type: "failed", reason, message: `"${action.label}" could not start: ${reason}` });
  }
  if (workspace.status === "error") return retryWorkspaceQuickAction(workspace.id, action, hostKey, leaf);
  return launchWorkspaceQuickAction(workspace.id, action, hostKey, undefined, leaf);
}

/** Runs a quick action in a workspace another machine returned for an item. */
export function runReturnedWorkspaceQuickAction(
  runtime: AppRuntime,
  workspace: { readonly id: string; readonly status?: string | undefined },
  itemType: WorkspaceDetail["item_type"],
  action: QuickAction,
  hostKey: string,
  leaf?: WorkspaceRuntimeLaunchLeaf,
): void {
  reportQuickAction(
    runtime,
    workspace.id,
    itemType,
    action,
    startReturnedWorkspaceQuickAction(workspace, action, hostKey, leaf),
  );
}

/** Runs a quick action's launch in the background and reports anything but a clean start. */
export function reportQuickAction(
  runtime: AppRuntime,
  workspaceId: string,
  itemType: WorkspaceDetail["item_type"] | undefined,
  action: QuickAction,
  launch: Effect.Effect<QuickActionOutcome, never, GeneratedApi | FleetSnapshotReads>,
): void {
  if (itemType !== undefined) reportWorkspaceOpened(runtime, itemType);
  runtime.runCommand(
    launch.pipe(
      Effect.flatMap((outcome) =>
        Effect.sync(() => {
          if (outcome.type === "started") return;
          if (outcome.type === "failed") {
            showFlash(outcome.message, { tone: "danger" });
            reportWorkspaceOpenError(runtime);
          } else showFlash(outcome.message, { tone: "warning" });
        }),
      ),
    ),
    {
      operation: "run workspace quick action",
      safeContext: { workspaceId, agent: action.agent },
      onFailure: () => {
        showFlash(`"${action.label}" could not start.`, { tone: "danger" });
        reportWorkspaceOpenError(runtime);
      },
    },
  );
}

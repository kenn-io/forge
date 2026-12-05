import type { LaunchTarget } from "../../api/types.js";

function isVisibleLaunchTarget(target: LaunchTarget): boolean {
  if (target.kind === "shell") return false;
  if (target.kind === "t3code" && !target.available) return false;
  return target.available || target.source !== "config";
}

/**
 * Whether a workspace on another host can use this target. The T3 Code chat
 * embeds this host's own T3 Code server, which cannot show a thread that runs
 * elsewhere.
 */
export function launchTargetWorksOnRemoteHost(target: Pick<LaunchTarget, "kind">): boolean {
  return target.kind !== "t3code";
}

function isAgentLaunchTarget(target: LaunchTarget): boolean {
  return target.kind === "agent" || target.kind === "acp" || target.kind === "t3code";
}

/** Orders agents alphabetically by label regardless of whether they came from
 *  config or builtin detection, keeping system targets (shells) after them in
 *  their original order. */
export function sortLaunchTargets(targets: readonly LaunchTarget[]): LaunchTarget[] {
  const agents = targets
    .filter(isAgentLaunchTarget)
    .sort((a, b) => a.label.localeCompare(b.label, undefined, { sensitivity: "base", numeric: true }));
  return [...agents, ...targets.filter((target) => !isAgentLaunchTarget(target))];
}

export function visibleLaunchTargets(targets: readonly LaunchTarget[]): LaunchTarget[] {
  return sortLaunchTargets(targets.filter(isVisibleLaunchTarget));
}

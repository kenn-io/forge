import { Setting } from "@kenn-io/kit-ui";

export type GroupingMode = "flat" | "byRepo";

const STORAGE_KEY = "kenn-forge:groupingMode";
const HIDE_ORG_KEY = "kenn-forge:hideOrgName";

// Legacy key for backward-compat reads.
const LEGACY_KEY = "kenn-forge:groupByRepo";

function storedText(key: string): Setting<string | null> {
  return new Setting<string | null>(key, null, { parse: (text) => text });
}

function readFromStorage(): GroupingMode {
  const raw = storedText(STORAGE_KEY).value;
  if (raw === "flat" || raw === "byRepo") return raw;
  return storedText(LEGACY_KEY).value === "false" ? "flat" : "byRepo";
}

function readHideOrgNameFromStorage(): boolean {
  return storedText(HIDE_ORG_KEY).value === "1";
}

export function createGroupingStore() {
  let mode = $state<GroupingMode>(readFromStorage());
  let hideOrgName = $state<boolean>(readHideOrgNameFromStorage());

  function getGroupingMode(): GroupingMode {
    return mode;
  }

  function setGroupingMode(value: GroupingMode): void {
    mode = value;
    storedText(STORAGE_KEY).set(value);
  }

  /** Backward-compat: true when mode is "byRepo". */
  function getGroupByRepo(): boolean {
    return mode === "byRepo";
  }

  /** Backward-compat: sets mode to "byRepo" or "flat". */
  function setGroupByRepo(value: boolean): void {
    setGroupingMode(value ? "byRepo" : "flat");
  }

  function getHideOrgName(): boolean {
    return hideOrgName;
  }

  function setHideOrgName(value: boolean): void {
    hideOrgName = value;
    storedText(HIDE_ORG_KEY).set(value ? "1" : "0");
  }

  return {
    getGroupingMode,
    setGroupingMode,
    getGroupByRepo,
    setGroupByRepo,
    getHideOrgName,
    setHideOrgName,
  };
}

export type GroupingStore = ReturnType<typeof createGroupingStore>;

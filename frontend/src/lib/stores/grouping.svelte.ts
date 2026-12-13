import { sharedStoredText } from "../utils/stored-text.js";

export type GroupingMode = "flat" | "byRepo";

const STORAGE_KEY = "kenn-forge:groupingMode";
const HIDE_ORG_KEY = "kenn-forge:hideOrgName";

// Legacy key for backward-compat reads.
const LEGACY_KEY = "kenn-forge:groupByRepo";

function readFromStorage(): GroupingMode {
  const raw = sharedStoredText(STORAGE_KEY).read();
  if (raw === "flat" || raw === "byRepo") return raw;
  return raw === null && sharedStoredText(LEGACY_KEY).read() === "false" ? "flat" : "byRepo";
}

function readHideOrgNameFromStorage(): boolean {
  return sharedStoredText(HIDE_ORG_KEY).read() === "1";
}

export function createGroupingStore() {
  let mode = $state<GroupingMode>(readFromStorage());
  let hideOrgName = $state<boolean>(readHideOrgNameFromStorage());

  function getGroupingMode(): GroupingMode {
    return mode;
  }

  function setGroupingMode(value: GroupingMode): void {
    mode = value;
    sharedStoredText(STORAGE_KEY).write(value);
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
    sharedStoredText(HIDE_ORG_KEY).write(value ? "1" : "0");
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

import { visitSetting } from "../visit-setting.js";

const setting = visitSetting("kenn-forge:navigationKeys", true, {
  parse: (text) => text !== "0",
  format: (value) => (value ? "1" : "0"),
});

/** Whether j, k, h, l, Enter, and the arrows browse lists and details, c copies, and m merges, in this browser. */
export function navigationKeysEnabled(): boolean {
  return setting.value;
}

export function setNavigationKeysEnabled(enabled: boolean): void {
  setting.set(enabled);
}

import { visitSetting } from "./visit-setting.js";

export type DetailActivityViewMode = "normal" | "compact";
export type DetailTimelineOrder = "grouped" | "chronological";

const STORAGE_KEY = "kenn-forge-detail-activity-view";
const ORDER_STORAGE_KEY = "kenn-forge-detail-timeline-order";

const mode = visitSetting<DetailActivityViewMode>(STORAGE_KEY, "normal", {
  parse: (text) => (text === "compact" ? "compact" : "normal"),
});
const order = visitSetting<DetailTimelineOrder>(ORDER_STORAGE_KEY, "grouped", {
  parse: (text) => (text === "chronological" ? "chronological" : "grouped"),
});

export function createDetailActivityViewStore() {
  let currentMode = $state(mode.value);
  let currentOrder = $state(order.value);
  function getMode(): DetailActivityViewMode {
    return currentMode;
  }

  function setMode(value: DetailActivityViewMode): void {
    currentMode = value;
    mode.set(value);
  }

  function getOrder(): DetailTimelineOrder {
    return currentOrder;
  }

  function setOrder(value: DetailTimelineOrder): void {
    currentOrder = value;
    order.set(value);
  }

  return {
    getMode,
    setMode,
    getOrder,
    setOrder,
  };
}

export type DetailActivityViewStore = ReturnType<typeof createDetailActivityViewStore>;

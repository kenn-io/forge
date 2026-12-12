import { Setting } from "@kenn-io/kit-ui";

export type DetailActivityViewMode = "normal" | "compact";
export type DetailTimelineOrder = "grouped" | "chronological";

const STORAGE_KEY = "kenn-forge-detail-activity-view";
const ORDER_STORAGE_KEY = "kenn-forge-detail-timeline-order";

export function createDetailActivityViewStore() {
  const mode = new Setting<DetailActivityViewMode>(STORAGE_KEY, "normal", {
    parse: (text) => (text === "compact" ? "compact" : "normal"),
  });
  const order = new Setting<DetailTimelineOrder>(ORDER_STORAGE_KEY, "grouped", {
    parse: (text) => (text === "chronological" ? "chronological" : "grouped"),
  });

  function getMode(): DetailActivityViewMode {
    return mode.value;
  }

  function setMode(value: DetailActivityViewMode): void {
    mode.set(value);
  }

  function getOrder(): DetailTimelineOrder {
    return order.value;
  }

  function setOrder(value: DetailTimelineOrder): void {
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

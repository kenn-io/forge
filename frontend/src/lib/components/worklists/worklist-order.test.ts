import { expect, it, vi } from "vite-plus/test";
import { readWorklistOrder, writeWorklistOrder } from "./worklist-items.js";

it("keeps the order on reopening when writes or removals are blocked, and resumes reading storage", () => {
  const key = "kenn-forge:worklists:order";
  localStorage.removeItem(key);
  const blockedWrite = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  writeWorklistOrder("score");
  expect(readWorklistOrder()).toBe("score");
  blockedWrite.mockRestore();
  writeWorklistOrder("score");
  const blockedRemove = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  writeWorklistOrder("agent");
  expect(readWorklistOrder()).toBe("agent");
  blockedRemove.mockRestore();
  writeWorklistOrder("agent");
  localStorage.setItem(key, "score");
  expect(readWorklistOrder()).toBe("score");
  localStorage.removeItem(key);
});

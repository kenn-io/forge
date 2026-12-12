import { afterEach, expect, it, vi } from "vitest";
import { sharedStoredText } from "./stored-text.js";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

it("retains blocked writes across reopening and reads storage after a successful write", () => {
  const key = "stored-text-test";
  localStorage.setItem(key, "old");
  const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  sharedStoredText(key).write("new");
  expect(sharedStoredText(key).read()).toBe("new");
  write.mockRestore();
  sharedStoredText(key).write("saved");
  localStorage.setItem(key, "other tab");
  expect(sharedStoredText(key).read()).toBe("other tab");
});

it("uses a later shared value after a blocked write", () => {
  const key = "stored-text-other-tab";
  localStorage.setItem(key, "old");
  const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  sharedStoredText(key).write("pending");
  expect(sharedStoredText(key).read()).toBe("pending");
  write.mockRestore();
  localStorage.setItem(key, "other tab");
  expect(sharedStoredText(key).read()).toBe("other tab");
});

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
  window.dispatchEvent(new StorageEvent("storage", { key, storageArea: localStorage }));
  expect(sharedStoredText(key).read()).toBe("other tab");
});

it("clears a blocked choice when another tab writes A to B to A", () => {
  const key = "stored-text-aba";
  localStorage.setItem(key, "A");
  const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  sharedStoredText(key).write("pending");
  write.mockRestore();
  localStorage.setItem(key, "B");
  localStorage.setItem(key, "A");
  window.dispatchEvent(new StorageEvent("storage", { key, oldValue: "A", newValue: "B", storageArea: localStorage }));
  window.dispatchEvent(new StorageEvent("storage", { key, oldValue: "B", newValue: "A", storageArea: localStorage }));
  expect(sharedStoredText(key).read()).toBe("A");
});

it("clears blocked choices for all keys when storage is cleared", () => {
  const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("blocked");
  });
  sharedStoredText("clear-one").write("one");
  sharedStoredText("clear-two").write("two");
  write.mockRestore();
  localStorage.clear();
  window.dispatchEvent(new StorageEvent("storage", { key: null, storageArea: localStorage }));
  expect(sharedStoredText("clear-one").read()).toBeNull();
  expect(sharedStoredText("clear-two").read()).toBeNull();
});

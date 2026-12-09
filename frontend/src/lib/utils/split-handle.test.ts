import { describe, expect, it } from "vite-plus/test";
import { SPLIT_HANDLE_SIZE } from "./split-handle.js";

describe("SPLIT_HANDLE_SIZE", () => {
  it("is a finite positive number", () => {
    expect(Number.isFinite(SPLIT_HANDLE_SIZE)).toBe(true);
    expect(SPLIT_HANDLE_SIZE).toBeGreaterThan(0);
  });
});

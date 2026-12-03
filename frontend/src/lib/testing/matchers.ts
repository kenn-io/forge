import { expect } from "vite-plus/test";

/** `expect.any(type)` typed as `unknown`, so the matcher does not spread `any` into the object that holds it. */
export function anyInstanceOf(type: abstract new (...args: never[]) => unknown): unknown {
  return expect.any(type);
}

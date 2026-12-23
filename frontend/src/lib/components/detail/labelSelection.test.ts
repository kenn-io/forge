import { describe, expect, it } from "vite-plus/test";

import type { Label } from "../../api/types.js";
import { nextCatalogLabels } from "./labelSelection.js";

const bug: Label = { name: "bug", color: "d73a4a", is_default: false };
const triage: Label = { name: "triage", color: "fbca04", is_default: false };
const stale: Label = { name: "legacy", color: "999999", is_default: false };

describe("nextCatalogLabelNames", () => {
  it("drops assigned labels missing from the catalog when adding a label", () => {
    expect(nextCatalogLabels([bug, stale], [bug, triage], "triage")).toEqual([bug, triage]);
  });

  it("drops assigned labels missing from the catalog when removing a label", () => {
    expect(nextCatalogLabels([bug, stale], [bug, triage], "bug")).toEqual([]);
  });

  it("sends a name once when two assigned labels share it", () => {
    expect(nextCatalogLabels([bug, { ...bug, color: "0075ca" }], [bug, triage], "triage")).toEqual([bug, triage]);
  });
});

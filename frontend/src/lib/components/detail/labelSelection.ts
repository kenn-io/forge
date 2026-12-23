import type { Label } from "../../api/types.js";

export function nextCatalogLabels(assignedLabels: Label[], catalogLabels: Label[], toggledName: string): Label[] {
  const assigned = new Map(assignedLabels.map((label) => [label.name, label]));
  if (!assigned.delete(toggledName)) {
    const label = catalogLabels.find((candidate) => candidate.name === toggledName);
    if (label) assigned.set(toggledName, label);
  }
  return [...assigned.values()];
}

import type { Label } from "../../api/types.js";

export function nextCatalogLabels(assignedLabels: Label[], catalogLabels: Label[], toggledName: string): Label[] {
  const catalogNames = new Set(catalogLabels.map((label) => label.name));
  // Labels are set by name, and two assigned labels can share one.
  const currentNames = [...new Set(assignedLabels.map((label) => label.name))].filter((name) => catalogNames.has(name));

  const nextNames = currentNames.includes(toggledName)
    ? currentNames.filter((name) => name !== toggledName)
    : [...currentNames, toggledName];
  return nextNames.flatMap((name) => {
    const label = catalogLabels.find((candidate) => candidate.name === name);
    return label === undefined ? [] : [label];
  });
}

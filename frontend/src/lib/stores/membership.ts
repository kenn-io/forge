export function membershipChange(previous: string[], next: string[]) {
  const before = new Set(previous);
  const after = new Set(next);
  return {
    add: [...after].filter((name) => !before.has(name)),
    remove: [...before].filter((name) => !after.has(name)),
  };
}

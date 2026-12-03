/** The element at `index` of a test fixture array; throws when the fixture is shorter. */
export function itemAt<T>(items: readonly T[], index: number): T {
  const item = items.at(index);
  if (item === undefined) throw new Error(`test fixture has no item at index ${index}`);
  return item;
}

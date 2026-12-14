import { buildItemRoute, type RoutableItemRef } from "../../stores/router.svelte.js";

export function openAfterAdd(
  item: RoutableItemRef,
  repoPath: string,
  itemType: "pr" | "issue",
  navigate: (route: string) => void,
  retryDetailLoad: () => void,
): void {
  if (item.repoPath !== repoPath || item.itemType !== itemType) {
    navigate(buildItemRoute(item));
    return;
  }
  retryDetailLoad();
}

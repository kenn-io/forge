import { VirtualizedFileDiff, Virtualizer } from "@pierre/diffs";

/** A diff virtualizer that can also place a line it has not drawn yet. */
export class DiffLineVirtualizer extends Virtualizer {
  private readonly fileDiffs = new Map<Element, Pick<VirtualizedFileDiff, "getLinePosition">>();

  override connect(...[container, instance]: Parameters<Virtualizer["connect"]>): () => void {
    if (instance instanceof VirtualizedFileDiff) this.fileDiffs.set(container, instance);
    return super.connect(container, instance);
  }

  override disconnect(container: HTMLElement): void {
    this.fileDiffs.delete(container);
    super.disconnect(container);
  }

  /** Viewport y coordinate of a line in the file rendered inside `file`. */
  lineTop(file: Element, line: number, side: "left" | "right" = "right"): number | undefined {
    for (const [container, fileDiff] of this.fileDiffs) {
      if (!file.contains(container)) continue;
      const position = fileDiff.getLinePosition(line, side === "left" ? "deletions" : "additions");
      return position && container.getBoundingClientRect().top + position.top;
    }
    return undefined;
  }
}

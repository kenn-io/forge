type RGBA = [number, number, number, number];

// Chrome reports rgb() and, for color-mix(), color(srgb 0-1 values / alpha).
function parseColor(color: string): RGBA {
  const n = (color.match(/[\d.]+/g) ?? []).map(Number);
  const scale = color.startsWith("color(") ? 255 : 1;
  return [n[0]! * scale, n[1]! * scale, n[2]! * scale, n[3] ?? 1];
}

// The color a box shows: its background composited over its ancestors'.
function paintedBackground(node: Element | null): RGBA {
  if (!node) return parseColor(getComputedStyle(document.documentElement).backgroundColor);
  const [r, g, b, a] = parseColor(getComputedStyle(node).backgroundColor);
  if (a >= 1) return [r, g, b, 1];
  const [br, bg, bb] = paintedBackground(node.parentElement);
  return [r * a + br * (1 - a), g * a + bg * (1 - a), b * a + bb * (1 - a), 1];
}

function luminance([r, g, b]: RGBA): number {
  return (0.2126 * r + 0.7152 * g + 0.0722 * b) / 255;
}

export function backgroundLuminance(node: Element): number {
  return luminance(paintedBackground(node));
}

export function textLuminance(node: Element): number {
  return luminance(parseColor(getComputedStyle(node).color));
}

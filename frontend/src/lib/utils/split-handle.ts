import brand from "@kenn-io/kit-ui/brand.json";

// Layout thickness of kit-ui's SplitResizeHandle, read from the brand token
// that sizes it. The handle is the whole divider: panes beside it draw no border.
export const SPLIT_HANDLE_SIZE = Number.parseFloat(brand.layout.splitHandleSize);

import { describe } from "vite-plus/test";

import { testListParity } from "./test/listFilterParity.js";

describe("issue list filters across desktop and phone", () => {
  testListParity("issues");
});

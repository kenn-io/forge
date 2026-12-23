import { describe } from "vite-plus/test";

import { testListParity } from "./test/listFilterParity.js";

describe("PR list filters across desktop and phone", () => {
  testListParity("pulls");
});

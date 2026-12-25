import { describe, expect, it } from "vite-plus/test";

import { matchCommands } from "./chat-commands.js";

describe("matchCommands", () => {
  it("matches accented and plain spellings in both directions", () => {
    const commands = ["Müller", "Muller"].map((name) => ({ name, description: "" }));
    for (const query of ["muller", "Müller"]) {
      expect(matchCommands(commands, query)).toEqual(commands);
    }
  });
});

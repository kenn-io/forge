import { describe, expect, it } from "vite-plus/test";

import { textMatchExamples } from "../../../test/textMatchExamples.js";
import { matchCommands } from "./chat-commands.js";

describe("matchCommands", () => {
  it.each(textMatchExamples)("finds $query in $text: $match", ({ query, text, match }) => {
    const command = { name: text, description: "" };
    expect(matchCommands([command], query)).toEqual(match ? [command] : []);
  });
});

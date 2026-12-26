import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";

const write = (message) => process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`);
// --resumable keeps one earlier session for the workspace, which a chat can list and load.
const resumable = process.argv.includes("--resumable");
let sessionId = "workspace-chat";
const update = (value) => write({ method: "session/update", params: { sessionId, update: value } });
let prompt;
let screenshotDirectory;
process.on("exit", () => {
  if (screenshotDirectory) rmSync(screenshotDirectory, { recursive: true, force: true });
});
let forgeServer;
let configOptions = [
  {
    id: "model",
    name: "Model",
    category: "model",
    type: "select",
    currentValue: "fast",
    options: [
      {
        group: "models",
        name: "Available models",
        options: [
          { value: "fast", name: "Fast" },
          { value: "deep", name: "Deep" },
        ],
      },
    ],
  },
  {
    id: "effort",
    name: "Effort",
    category: "thought_level",
    type: "select",
    currentValue: "low",
    options: [
      { value: "low", name: "Low" },
      { value: "high", name: "High" },
    ],
  },
  {
    id: "mode",
    name: "Mode",
    category: "mode",
    type: "select",
    currentValue: "ask",
    options: [
      { value: "ask", name: "Ask" },
      { value: "plan", name: "Plan" },
    ],
  },
];
for await (const line of createInterface({ input: process.stdin })) {
  const request = JSON.parse(line);
  switch (request.method) {
    case "initialize":
      write({
        id: request.id,
        result: {
          protocolVersion: 1,
          agentCapabilities: {
            promptCapabilities: { image: true },
            mcpCapabilities: { http: true },
            ...(resumable ? { loadSession: true, sessionCapabilities: { list: {} } } : {}),
          },
        },
      });
      break;
    case "session/new":
      if (realpathSync(request.params.cwd) !== realpathSync(process.cwd()))
        throw new Error("Wrong workspace directory");
      for (const server of request.params.mcpServers) {
        if (server.name !== "kenn-forge") throw new Error("Unexpected MCP server");
        forgeServer = server;
        const response = await fetch(server.url, {
          method: "POST",
          headers: {
            ...Object.fromEntries(server.headers.map((header) => [header.name, header.value])),
            "Content-Type": "application/json",
            Accept: "application/json, text/event-stream",
          },
          body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list", params: {} }),
        });
        if (!response.ok || !(await response.text()).includes("kenn_forge_"))
          throw new Error("Forge MCP tools unavailable");
      }
      write({ id: request.id, result: { sessionId: "workspace-chat", configOptions } });
      break;
    case "session/list":
      if (realpathSync(request.params.cwd) !== realpathSync(process.cwd()))
        throw new Error("Wrong workspace directory");
      write({
        id: request.id,
        result: {
          sessions: [
            {
              sessionId: "earlier-chat",
              cwd: request.params.cwd,
              title: "Earlier parser work",
              updatedAt: "2026-11-20T10:00:00Z",
            },
          ],
        },
      });
      break;
    case "session/load":
      if (request.params.sessionId !== "earlier-chat") {
        write({ id: request.id, error: { code: -32002, message: `Resource not found: ${request.params.sessionId}` } });
        break;
      }
      sessionId = request.params.sessionId;
      update({ sessionUpdate: "user_message_chunk", content: { type: "text", text: "Where did we leave off?" } });
      update({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "We stopped at the parser tests." },
      });
      write({ id: request.id, result: { configOptions } });
      break;
    case "session/set_config_option": {
      const option = configOptions.find((option) => option.id === request.params.configId);
      option.currentValue = request.params.value;
      if (option.id === "model") configOptions.find((option) => option.id === "effort").currentValue = "low";
      write({ id: request.id, result: { configOptions } });
      break;
    }
    case "session/prompt":
      prompt = request.id;
      if (request.params.prompt[0]?.text === "Interrupt tool call") {
        update({
          sessionUpdate: "tool_call",
          toolCallId: "interrupted-tool",
          title: "Interrupted tool",
          status: "failed",
        });
        write({
          id: prompt,
          error: { code: -32603, message: "Tool call interrupted", data: { detail: "No result returned" } },
        });
        prompt = undefined;
        break;
      }
      if (request.params.prompt[0]?.text === "Show screenshot") {
        screenshotDirectory ??= mkdtempSync(join(tmpdir(), "acp-screenshot-"));
        const path = join(screenshotDirectory, "panel screenshot.svg");
        writeFileSync(
          path,
          '<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360"><rect width="640" height="360" fill="#172033"/><text x="32" y="60" fill="#ffffff" font-size="28">Panel screenshot</text><rect x="32" y="100" width="576" height="200" rx="8" fill="#334155"/><text x="56" y="150" fill="#ffffff" font-size="20">Image delivered from the agent host</text></svg>',
        );
        // Match Codex ImageViewReporter: a file reference, with no image bytes.
        update({
          sessionUpdate: "tool_call",
          toolCallId: "view-image",
          title: `View Image ${path}`,
          kind: "read",
          status: "completed",
          rawInput: { path },
          locations: [{ path }],
          content: [{ type: "content", content: { type: "resource_link", name: "Panel screenshot", uri: path } }],
        });
        write({ id: prompt, result: { stopReason: "end_turn" } });
        break;
      }
      if (request.params.prompt.some((block) => block.type === "image")) {
        const image = request.params.prompt.find((block) => block.type === "image");
        update({
          sessionUpdate: "agent_message_chunk",
          content: { type: "text", text: `Received image: ${image.mimeType} ${image.data}` },
        });
        write({ id: prompt, result: { stopReason: "end_turn" } });
        break;
      }
      if (request.params.prompt[0]?.text === "Build a PR dashboard") {
        const response = await fetch(forgeServer.url, {
          method: "POST",
          headers: {
            ...Object.fromEntries(forgeServer.headers.map((header) => [header.name, header.value])),
            "Content-Type": "application/json",
            Accept: "application/json, text/event-stream",
          },
          body: JSON.stringify({
            jsonrpc: "2.0",
            id: 2,
            method: "tools/call",
            params: {
              name: "kenn_forge_render_app",
              arguments: {
                title: "PR attention dashboard",
                html: readFileSync(new URL("../../../examples/mcp-apps/pr-dashboard.html", import.meta.url), "utf8"),
              },
            },
          }),
        });
        const wire = await response.text();
        const rpc = JSON.parse(
          wire.startsWith("event:")
            ? wire
                .split("\n")
                .find((line) => line.startsWith("data:"))
                .slice(5)
            : wire,
        );
        if (rpc.error || rpc.result.isError) throw new Error(wire);
        update({
          sessionUpdate: "tool_call",
          toolCallId: "render-app",
          title: "Render generated component",
          status: "completed",
          content: rpc.result.content.map((content) => ({ type: "content", content })),
        });
        write({ id: prompt, result: { stopReason: "end_turn" } });
        break;
      }
      if (request.params.prompt[0]?.text === "Link a pull request") {
        update({
          sessionUpdate: "agent_message_chunk",
          content: {
            type: "text",
            text: "The fix is in [the tools PR](https://github.com/acme/tools/pull/1). See also [the guide](https://example.com/guide) and [an upstream issue](https://github.com/example-org/library/issues/3).",
          },
        });
        write({ id: prompt, result: { stopReason: "end_turn" } });
        break;
      }
      if (request.params.prompt[0]?.text === "exit") {
        write({ id: prompt, result: { stopReason: "end_turn" } });
        process.stderr.write("fatal: fixture agent out of memory\n");
        setTimeout(() => process.exit(7), 10);
        break;
      }
      update({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "I am working in the **workspace**.\n\n" },
      });
      update({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "```ts\nconst ready = true;\n```\n" },
      });
      update({ sessionUpdate: "tool_call", toolCallId: "edit", title: "Update workspace file", status: "pending" });
      write({
        id: "permission",
        method: "session/request_permission",
        params: {
          sessionId: "workspace-chat",
          toolCall: { toolCallId: "edit", title: "Update workspace file" },
          options: [
            { optionId: "allow", name: "Allow once", kind: "allow_once" },
            { optionId: "deny", name: "Reject", kind: "reject_once" },
          ],
        },
      });
      break;
    case "session/cancel":
      write({ id: prompt, result: { stopReason: "cancelled" } });
      break;
    default:
      if (request.id === "permission") {
        update({ sessionUpdate: "tool_call_update", toolCallId: "edit", status: "completed" });
        update({
          sessionUpdate: "agent_message_chunk",
          content: { type: "text", text: "Permission received. The turn is complete." },
        });
        write({ id: prompt, result: { stopReason: "end_turn" } });
      }
  }
}

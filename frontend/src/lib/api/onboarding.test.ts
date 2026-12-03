import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { FleetSnapshotReadsLive } from "./fleet-snapshot.js";
import { makeGeneratedApiLayer, type GeneratedClient } from "./generated-api.js";
import { workspaceResponse } from "../testing/api-fixtures.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import type { PullRequest } from "./types.js";

import { createPullRequestWorkspace } from "./onboarding.ts";

describe("onboarding API", () => {
  it.effect("creates a workspace with the pull request's full provider identity", () => {
    let receivedBody: unknown;
    const createWorkspace: GeneratedClient["WorkspacesService"]["createWorkspace"] = async (body) => {
      receivedBody = body;
      return workspaceResponse({ id: "ws-42", status: "provisioning" });
    };
    const pull = {
      Number: 42,
      repo: {
        provider: "github",
        platform_host: "ghe.example.com",
        platform_repo_id: 1001,
        owner: "acme",
        name: "forge",
        repo_path: "acme/forge",
      },
    } as PullRequest;

    return Effect.gen(function* () {
      const workspace = yield* createPullRequestWorkspace(pull);

      assert.deepStrictEqual(workspace, { id: "ws-42", status: "provisioning" });
      assert.deepStrictEqual(receivedBody, {
        provider: "github",
        platform_host: "ghe.example.com",
        platform_repo_id: 1001,
        owner: "acme",
        name: "forge",
        mr_number: 42,
      });
    }).pipe(
      Effect.provide(
        Layer.provideMerge(
          FleetSnapshotReadsLive,
          makeGeneratedApiLayer(makeGeneratedClient({ WorkspacesService: { createWorkspace } })),
        ),
      ),
    );
  });
});

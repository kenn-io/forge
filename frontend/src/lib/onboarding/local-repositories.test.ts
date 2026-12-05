import { Effect } from "effect";
import { describe, expect, it, vi } from "vite-plus/test";
import { GeneratedApi } from "../api/generated-api.js";
import { InvalidProjectIntake } from "../api/project-intake.js";
import { ProjectMutationWorkflow } from "../components/terminal/project-mutation-workflow.js";
import { LocalRepositories } from "./local-repositories.svelte.js";

const mocks = vi.hoisted(() => ({ scan: vi.fn() }));
vi.mock("../api/project-intake.js", async (original) => ({
  ...(await original<typeof import("../api/project-intake.js")>()),
  listLocalRepositories: mocks.scan,
}));

describe("local repositories", () => {
  it("keeps a typed path when a scan finishes later", async () => {
    let finish!: (value: { repositories: { name: string; local_path: string }[] }) => void;
    mocks.scan.mockReturnValue(
      Effect.promise(
        () =>
          new Promise((resolve) => {
            finish = resolve;
          }),
      ),
    );
    const local = new LocalRepositories();
    const scan = Effect.runPromise(local.scan().pipe(Effect.provideService(GeneratedApi, {} as never)));
    local.add("/code/manual");
    finish({ repositories: [{ name: "found", local_path: "/code/found" }] });
    await scan;
    expect(local.rows.map((row) => row.path)).toEqual(["/code/manual", "/code/found"]);
  });

  it("retries failed paths without registering successes twice", async () => {
    const paths: string[] = [];
    const local = new LocalRepositories();
    local.add("/code/a");
    local.add("/code/b");
    const workflow = {
      acceptRegisterExisting: ({ path }: { path: string }) => {
        paths.push(path);
        return Effect.succeed(
          path === "/code/b" && paths.length === 2
            ? Effect.fail(InvalidProjectIntake.make({ message: "invalid" }))
            : Effect.succeed({} as never),
        );
      },
      acceptClone: () => Effect.die("unused"),
      forgetProject: () => Effect.void,
    };
    const run = () => Effect.runPromise(local.commit().pipe(Effect.provideService(ProjectMutationWorkflow, workflow)));
    expect(await run()).toBe(false);
    expect(local.rows[1]?.error).toBe("invalid");
    expect(await run()).toBe(true);
    expect(paths).toEqual(["/code/a", "/code/b", "/code/b"]);
  });
});

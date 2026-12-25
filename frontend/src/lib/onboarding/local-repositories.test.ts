import { Effect, Layer } from "effect";
import { describe, expect, it, vi } from "vite-plus/test";
import { GeneratedApi, makeGeneratedApiLayer } from "../api/generated-api.js";
import { InvalidProjectIntake } from "../api/project-intake.js";
import { ApiProblemError } from "../api/effect-errors.js";
import {
  ProjectMutationWorkflow,
  ProjectMutationWorkflowLive,
} from "../components/terminal/project-mutation-workflow.js";
import { makeGeneratedClient } from "../testing/generated-client.js";
import { LocalRepositories } from "./local-repositories.svelte.js";

const mocks = vi.hoisted(() => ({ scan: vi.fn() }));
vi.mock("../api/project-intake.js", async (original) => ({
  ...(await original<typeof import("../api/project-intake.js")>()),
  listLocalRepositories: mocks.scan,
}));

describe("local repositories", () => {
  it("keeps a typed path when a scan finishes later", async () => {
    let finish!: (value: {
      home_dir: string;
      searched_dirs: string[];
      repositories: { name: string; local_path: string; added: boolean }[];
    }) => void;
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
    finish({
      home_dir: "/home/user",
      searched_dirs: ["/home/user/code"],
      repositories: [{ name: "found", local_path: "/code/found", added: false }],
    });
    await scan;
    expect(local.rows.map((row) => row.path)).toEqual(["/code/manual", "/code/found"]);
  });

  it("selects discoveries and retains registered repositories", async () => {
    mocks.scan.mockReturnValue(
      Effect.succeed({
        home_dir: "/home/user",
        searched_dirs: ["/home/user/code"],
        repositories: [
          { name: "new", local_path: "/code/new", added: false },
          { name: "saved", local_path: "/code/saved", added: true },
        ],
      }),
    );
    const local = new LocalRepositories();
    await Effect.runPromise(local.scan().pipe(Effect.provideService(GeneratedApi, {} as never)));
    expect(local.rows.map(({ path, checked, added }) => ({ path, checked, added }))).toEqual([
      { path: "/code/new", checked: true, added: false },
      { path: "/code/saved", checked: true, added: true },
    ]);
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

  it.each([".", "repo", "../repo", "C:repo"])("rejects relative path %s before registration", async (path) => {
    const local = new LocalRepositories();
    local.draft = path;
    const workflow = { acceptRegisterExisting: vi.fn(), acceptClone: vi.fn(), forgetProject: () => Effect.void };
    expect(await Effect.runPromise(local.commit().pipe(Effect.provideService(ProjectMutationWorkflow, workflow)))).toBe(
      false,
    );
    expect(local.rows[0]?.error).toBe("Enter an absolute repository path.");
    expect(workflow.acceptRegisterExisting).not.toHaveBeenCalled();
  });

  it.each([
    ["/code/repo", "/code/repo"],
    ["~/code/repo", "~/code/repo"],
    ["~\\code\\repo", "~\\code\\repo"],
    ["C:\\code\\repo", "C:\\code\\repo"],
    ["C:/code/repo", "C:/code/repo"],
    ["\\\\server\\share\\repo", "\\\\server\\share\\repo"],
    ['"C:\\code\\webshop"', "C:\\code\\webshop"],
    [' "C:\\code\\webshop" ', "C:\\code\\webshop"],
    ['"C:\\code\\web\u2028shop"', "C:\\code\\web\u2028shop"],
  ])("submits absolute path %s", async (pasted, path) => {
    const local = new LocalRepositories();
    local.draft = pasted;
    const acceptRegisterExisting = vi.fn(() => Effect.succeed(Effect.succeed({} as never)));
    const workflow = {
      acceptRegisterExisting,
      acceptClone: () => Effect.die("unused"),
      forgetProject: () => Effect.void,
    };
    expect(await Effect.runPromise(local.commit().pipe(Effect.provideService(ProjectMutationWorkflow, workflow)))).toBe(
      true,
    );
    expect(local.rows[0]?.path).toBe(path);
    expect(acceptRegisterExisting).toHaveBeenCalledWith(expect.objectContaining({ path }));
  });

  it("registers the folder the server resolves a typed ~ path to", async () => {
    const validateFilesystemRepo = vi.fn().mockResolvedValue({ is_valid: true, root_path: "/home/user/code/repo" });
    const registerProject = vi.fn().mockResolvedValue({ id: "prj_1" });
    const api = makeGeneratedApiLayer(
      makeGeneratedClient({ SystemService: { validateFilesystemRepo }, ProjectsService: { registerProject } }),
    );
    const local = new LocalRepositories();
    local.draft = "~/code/repo";

    const commit = local.commit().pipe(Effect.provide(Layer.provide(ProjectMutationWorkflowLive, api)));

    expect(await Effect.runPromise(commit)).toBe(true);
    expect(validateFilesystemRepo).toHaveBeenCalledWith({ path: "~/code/repo" }, expect.anything());
    expect(registerProject).toHaveBeenCalledWith({ local_path: "/home/user/code/repo" }, expect.anything());
  });

  it("treats a path registered since scanning as added", async () => {
    const local = new LocalRepositories();
    local.draft = "/code/saved";
    const workflow = {
      acceptRegisterExisting: () =>
        Effect.succeed(
          Effect.fail(
            new ApiProblemError({ operation: "register project", httpStatus: 409, problem: { code: "conflict" } }),
          ),
        ),
      acceptClone: () => Effect.die("unused"),
      forgetProject: () => Effect.void,
    };
    expect(await Effect.runPromise(local.commit().pipe(Effect.provideService(ProjectMutationWorkflow, workflow)))).toBe(
      true,
    );
    expect(local.rows[0]?.added).toBe(true);
  });

  it("keeps the submission fixed while registration runs", async () => {
    const local = new LocalRepositories();
    local.add("/code/a");
    let finish!: () => void;
    const pending = new Promise<void>((resolve) => {
      finish = resolve;
    });
    const paths: string[] = [];
    const workflow = {
      acceptRegisterExisting: ({ path }: { path: string }) => {
        paths.push(path);
        return Effect.succeed(Effect.promise(() => pending).pipe(Effect.as({} as never)));
      },
      acceptClone: () => Effect.die("unused"),
      forgetProject: () => Effect.void,
    };
    const result = Effect.runPromise(local.commit().pipe(Effect.provideService(ProjectMutationWorkflow, workflow)));
    await vi.waitFor(() => expect(local.busy).toBe(true));
    local.add("/code/b");
    expect(local.rows.map((row) => row.path)).toEqual(["/code/a"]);
    finish();
    expect(await result).toBe(true);
    expect(paths).toEqual(["/code/a"]);
  });
});

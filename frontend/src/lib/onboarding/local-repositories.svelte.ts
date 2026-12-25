import { Effect } from "effect";
import { listLocalRepositories, projectIntakeFailureMessage } from "../api/project-intake.js";
import {
  ProjectMutationWorkflow,
  projectMutationFailureMessage,
  projectMutationKey,
} from "../components/terminal/project-mutation-workflow.js";

export interface LocalRow {
  path: string;
  name?: string;
  checked: boolean;
  added: boolean;
  error?: string;
}

export const normalizeRepositoryPath = (path: string) => path.trim().replace(/^"([\s\S]*)"$/, "$1");

export class LocalRepositories {
  rows = $state<LocalRow[]>([]);
  loading = $state(true);
  busy = $state(false);
  error = $state<string | null>(null);
  draft = $state("");
  homeDir = $state("");
  searchedDirs = $state<string[]>([]);

  scan() {
    return listLocalRepositories().pipe(
      Effect.match({
        onFailure: (failure) => {
          this.error = projectIntakeFailureMessage(failure);
        },
        onSuccess: ({ repositories, home_dir, searched_dirs }) => {
          this.homeDir = home_dir;
          this.searchedDirs = searched_dirs;
          // Paths added while the scan ran could not expand "~" yet.
          for (const row of this.rows.splice(0)) {
            row.path = this.normalize(row.path);
            if (!this.rows.some((item) => item.path === row.path)) this.rows.push(row);
          }
          for (const repo of repositories) {
            const existing = this.rows.find((row) => row.path === repo.local_path);
            if (existing) {
              if (repo.added) {
                existing.added = true;
                existing.checked = true;
              }
            } else {
              this.rows.push({ path: repo.local_path, name: repo.name, checked: true, added: repo.added });
            }
          }
        },
      }),
      Effect.ensuring(
        Effect.sync(() => {
          this.loading = false;
        }),
      ),
    );
  }

  normalize(path: string) {
    const typed = normalizeRepositoryPath(path);
    const home = this.homeDir.replace(/[\\/]+$/, "");
    return home ? typed.replace(/^~(?=$|[\\/])/, () => home) : typed;
  }

  add(path: string) {
    path = this.normalize(path);
    if (!path || this.busy) return;
    const existing = this.rows.find((row) => row.path === path);
    if (existing) existing.checked = true;
    else this.rows.push({ path, checked: true, added: false });
  }

  commit() {
    return Effect.gen({ self: this }, function* () {
      if (this.busy) return false;
      this.add(this.draft);
      this.draft = "";
      this.busy = true;
      const paths = this.rows.filter((row) => row.checked && !row.added).map((row) => row.path);
      let ok = true;
      try {
        const workflow = yield* ProjectMutationWorkflow;
        for (const path of paths) {
          const row = this.rows.find((item) => item.path === path)!;
          delete row.error;
          if (!/^(?:\/|[a-zA-Z]:[\\/]|\\\\[^\\]+\\[^\\]+)/.test(path)) {
            row.error = "Enter an absolute repository path.";
            ok = false;
            continue;
          }
          const key = projectMutationKey("register", undefined, [path]);
          const acknowledgement = yield* workflow.acceptRegisterExisting({ key, path });
          const result = yield* Effect.result(acknowledgement);
          yield* workflow.forgetProject(key);
          if (
            result._tag === "Failure" &&
            !(result.failure._tag === "ApiProblemError" && result.failure.httpStatus === 409)
          ) {
            row.error = projectMutationFailureMessage(result.failure);
            ok = false;
          } else row.added = true;
        }
        return ok;
      } finally {
        this.busy = false;
      }
    }).pipe(
      Effect.catch((failure) =>
        Effect.sync(() => {
          this.error = projectMutationFailureMessage(failure);
          return false;
        }),
      ),
    );
  }
}

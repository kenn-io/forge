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

export class LocalRepositories {
  rows = $state<LocalRow[]>([]);
  loading = $state(true);
  busy = $state(false);
  error = $state<string | null>(null);

  scan() {
    return listLocalRepositories().pipe(
      Effect.match({
        onFailure: (failure) => {
          this.error = projectIntakeFailureMessage(failure);
        },
        onSuccess: ({ repositories }) => {
          for (const repo of repositories) {
            if (!this.rows.some((row) => row.path === repo.local_path)) {
              this.rows.push({ path: repo.local_path, name: repo.name, checked: true, added: false });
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

  add(path: string) {
    path = path.trim();
    if (!path || this.busy) return;
    const existing = this.rows.find((row) => row.path === path);
    if (existing) existing.checked = true;
    else this.rows.push({ path, checked: true, added: false });
  }

  commit() {
    return Effect.gen({ self: this }, function* () {
      if (this.busy) return false;
      this.busy = true;
      const paths = this.rows.filter((row) => row.checked && !row.added).map((row) => row.path);
      let ok = true;
      try {
        const workflow = yield* ProjectMutationWorkflow;
        for (const path of paths) {
          const row = this.rows.find((item) => item.path === path)!;
          delete row.error;
          const key = projectMutationKey("register", undefined, [path]);
          const acknowledgement = yield* workflow.acceptRegisterExisting({ key, path });
          const result = yield* Effect.result(acknowledgement);
          yield* workflow.forgetProject(key);
          if (result._tag === "Failure") {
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

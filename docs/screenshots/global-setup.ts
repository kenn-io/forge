import { ensureE2EServerBinary } from "../../frontend/tests/e2e-full/support/e2eServer";

// Build the frontend and the e2e server binary once, before any hook starts
// its timeout. On a cold Go cache the build alone can outlast a beforeAll
// budget. Workers inherit PLAYWRIGHT_E2E_SERVER_BINARY and spawn the binary
// directly instead of `go run`.
export default async function globalSetup(): Promise<void> {
  await ensureE2EServerBinary();
}

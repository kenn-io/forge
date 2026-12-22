/**
 * This file was auto-generated from frontend/openapi/openapi.yaml.
 * Do not make direct changes to the file.
 */

export const schemaConstraints = {
  ACP: {
    font_size: { minimum: 8, maximum: 32 },
  },
  ACPQueuedPrompt: {
    generation: { minimum: 0 },
  },
  ACPSettingsUpdate: {
    font_size: { minimum: 8, maximum: 32 },
  },
  ACPSupervision: {
    generation: { minimum: 0 },
  },
  ACPTurnRecord: {
    generation: { minimum: 0 },
  },
  Assignment: {
    uid: { minimum: 0 },
  },
  Connection: {
    uid: { minimum: 0 },
  },
  CreateEnrollmentTokenInputBody: {
    expires_in_seconds: { minimum: 1, maximum: 86400 },
  },
  CreateWorktreeFromMergeRequestInputBody: {
    number: { minimum: 1 },
  },
  Detail: {
    initial_timeline_entry_limit: { minimum: 10, maximum: 250 },
  },
  DiffDescriptor: {
    snapshot_revision: { minimum: 0 },
  },
  ExternalContextActionInput: {
    max_length: { minimum: 1, maximum: 16384 },
  },
  FederationDiffDescriptorRequest: {
    pull_number: { minimum: 1 },
  },
  FullSyncStatus: {
    settled_generation: { minimum: 0 },
    successful_generation: { minimum: 0 },
  },
  HostCapacity: {
    memoryAvailableBytes: { minimum: 0 },
    memoryTotalBytes: { minimum: 0 },
  },
  ItemIdentity: {
    number: { minimum: 1 },
  },
  NeutralHost: {
    generation: { minimum: 0 },
  },
  NeutralSnapshot: {
    generation: { minimum: 0 },
  },
  RawSnapshot: {
    generation: { minimum: 0 },
  },
  Snapshot: {
    generation: { minimum: 0 },
  },
  SyncSettingsResponse: {
    budget_per_hour: { minimum: 50, maximum: 15000 },
  },
  SyncSettingsUpdate: {
    budget_per_hour: { minimum: 50, maximum: 15000 },
  },
  Terminal: {
    retained_sessions: { minimum: 0, maximum: 100 },
  },
  TriggerSyncResponse: {
    generation: { minimum: 0 },
  },
  TurnOnSearchByMeaningInputBody: {
    shown_bytes: { minimum: 0 },
  },
  VisiblePullRef: {
    number: { minimum: 1 },
  },
  WorkerIdentity: {
    uid: { minimum: 0 },
  },
  WorkerWorkspaceTargetRequest: {
    number: { minimum: 1 },
  },
  WorklistItemRef: {
    number: { minimum: 1 },
  },
  WorklistItemResponse: {
    score: { minimum: 1, maximum: 10 },
  },
  WorkspaceChat: {
    messageCursor: { minimum: 0 },
  },
  WorkspaceChatCommand: {
    generation: { minimum: 0 },
  },
  WorkspaceChatMessage: {
    version: { minimum: 0 },
  },
  WorkspaceLaunchPull: {
    snapshot_revision: { minimum: 1 },
  },
  WorkspaceLaunchSpec: {
    item_number: { minimum: 0 },
  },
  WorkspaceSettingsUpdate: {
    idle_runtime_stop_hours: { minimum: 0, maximum: 720 },
  },
  WorkspaceTargetSelection: {
    number: { minimum: 1 },
  },
} as const;

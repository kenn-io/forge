package agentactivity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.kenn.io/kit/atomicfile"
	gitcmd "go.kenn.io/kit/git/cmd"
)

type State string

const (
	StateIdle    State = "idle"
	StateWorking State = "working"
	// StateWaiting is a session whose turn ended while its background tasks
	// or scheduled wakeups still run, so it will resume without a person.
	StateWaiting  State = "waiting"
	StateInput    State = "input"
	StateApproval State = "approval"
	StateDone     State = "done"
)

const RuntimeSessionKeyEnv = "KENN_FORGE_RUNTIME_SESSION_KEY"

var (
	errInvalidReport = errors.New("invalid report")
	errEmptyReport   = errors.New("empty report")
)

type Report struct {
	Agent             string `json:"agent"`
	SessionID         string `json:"session_id"`
	RuntimeSessionKey string `json:"runtime_session_key"`
	CWD               string `json:"cwd"`
	State             State  `json:"state"`
	// Continued marks an idle session that resumed or forked an earlier
	// conversation, rather than one that started fresh. A compaction is not one:
	// it can fire mid-turn.
	Continued   bool `json:"continued,omitempty"`
	PendingWork bool `json:"pending_work,omitempty"`
	// MainState is the main agent's latest state apart from permission prompts.
	MainState State `json:"main_state,omitempty"`
	// Prompts are the permission requests that may still be open. The session
	// awaits approval while there are any.
	Prompts   []Prompt  `json:"prompts,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Prompt identifies the tool call an agent asked permission for. A permission
// request carries no call ID, so the tool and its input stand in.
type Prompt struct {
	// AgentID is empty for the main agent.
	AgentID     string `json:"agent_id,omitempty"`
	ToolName    string `json:"tool_name,omitempty"`
	InputDigest string `json:"input_digest,omitempty"`
}

// trackPrompts records a permission request, or removes the ones its agent has
// moved past. A call's result answers only its own prompt, while the agent's
// next tool call or answered question ends all of its prompts, since a denied
// call has no result.
func (r *Report) trackPrompts(hook HookEvent) {
	prompt := Prompt{AgentID: hook.AgentID, ToolName: hook.ToolName, InputDigest: toolInputDigest(hook.ToolInput)}
	question := isUserInputTool(hook.ToolName)
	switch {
	case hook.HookEventName == "PermissionRequest":
		r.Prompts = append(r.Prompts, prompt)
	case hook.HookEventName == "Notification" && hook.NotificationType == "permission_prompt",
		hook.AgentID != "" && hook.HookEventName == "PreToolUse" && question:
		// A permission notice isn't progress, and a subagent's question still
		// waits on a person.
	case (hook.HookEventName == "PostToolUse" || hook.HookEventName == "PostToolUseFailure") && !question:
		if i := slices.Index(r.Prompts, prompt); i >= 0 {
			r.Prompts = slices.Delete(r.Prompts, i, i+1)
		}
	default:
		r.Prompts = slices.DeleteFunc(r.Prompts, func(p Prompt) bool { return p.AgentID == hook.AgentID })
	}
}

// trackSubagent applies a subagent's hook and reports whether it opened or
// ended a prompt.
func (r *Report) trackSubagent(hook HookEvent, now time.Time) bool {
	open := len(r.Prompts)
	r.trackPrompts(hook)
	if len(r.Prompts) == open {
		return false
	}
	switch {
	case len(r.Prompts) > 0:
		r.State = StateApproval
	case r.MainState == StateWaiting || r.MainState == StateInput:
		r.State = r.MainState
	default:
		r.State = StateWorking
	}
	r.UpdatedAt = now
	return true
}

// toolInputDigest identifies a tool call's input. Codex adds its reason for
// asking as a description on the permission request only.
func toolInputDigest(input any) string {
	if fields, ok := input.(map[string]any); ok {
		fields = maps.Clone(fields)
		delete(fields, "description")
		input = fields
	}
	if input == nil {
		return ""
	}
	data, err := json.Marshal(input, json.Deterministic(true))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type Snapshot struct {
	State     State
	UpdatedAt time.Time
}

type storedReport struct {
	Report
	path string
}

// HookEvent is the agent-neutral lifecycle payload shared by hook integrations.
// Agent-specific payload fields are ignored unless they affect activity or idle stop.
type HookEvent struct {
	SessionID        string `json:"session_id"`
	CWD              string `json:"cwd"`
	TranscriptPath   string `json:"transcript_path,omitempty"`
	HookEventName    string `json:"hook_event_name"`
	ToolName         string `json:"tool_name,omitempty"`
	ToolInput        any    `json:"tool_input,omitempty"`
	NotificationType string `json:"notification_type,omitempty"`
	AgentID          string `json:"agent_id,omitempty"`
	// Source is how a SessionStart session began: startup, resume, clear, compact or fork.
	Source string `json:"source,omitempty"`
	// Reason is why a SessionEnd session ended, as the agent names it. Claude
	// and the agents that share its reasons report "other" for a termination
	// signal.
	Reason          string   `json:"reason,omitempty"`
	BackgroundTasks any      `json:"background_tasks,omitempty"`
	SessionCrons    any      `json:"session_crons,omitempty"`
	_               struct{} `json:"-" additionalProperties:"true"`
}

type Store struct {
	root string
	now  func() time.Time
	// OnStateChange, when set before the store is used, runs with the reporting
	// agent after a session's report is added, removed or changes state. A
	// repeated state is silent. It must not call back into the store's writers.
	OnStateChange func(agent string)

	// reportLock is a one-token lock serializing each report's read, merge
	// and write, so one event's merge can't overwrite another's concurrent
	// update.
	reportLock chan struct{}

	cacheMu      sync.Mutex
	cacheFiles   map[string]os.FileInfo
	cacheReports []storedReport
	// cacheComplete is false when a cached file could not be read as a report.
	cacheComplete bool
}

func NewStore(root string) *Store {
	return NewStoreWithClock(root, time.Now)
}

// NewStoreWithClock timestamps reports using now.
func NewStoreWithClock(root string, now func() time.Time) *Store {
	return &Store{root: root, now: now, reportLock: make(chan struct{}, 1)}
}

func (s *Store) HandleHook(ctx context.Context, agent string, input io.Reader, runtimeSessionKey string) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	var hook HookEvent
	if err := json.UnmarshalRead(io.LimitReader(input, 1<<20), &hook); err != nil {
		return fmt.Errorf("decode agent hook: %w", err)
	}
	return s.HandleEvent(ctx, agent, &hook, runtimeSessionKey)
}

// HandleEvent records activity for a launched runtime session. For eligible
// main-agent hooks, it updates hook.CWD to the Git checkout root, or its
// canonical path if Git fails, even when the event does not produce an
// activity report.
func (s *Store) HandleEvent(ctx context.Context, agent string, hook *HookEvent, runtimeSessionKey string) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	if hook.AgentID != "" {
		switch hook.HookEventName {
		case "PermissionRequest", "PreToolUse", "PostToolUse", "PostToolUseFailure":
		default:
			return nil
		}
	}
	agent = strings.ToLower(strings.TrimSpace(agent))
	hook.SessionID = strings.TrimSpace(hook.SessionID)
	runtimeSessionKey = strings.TrimSpace(runtimeSessionKey)
	if agent == "" || hook.SessionID == "" || runtimeSessionKey == "" {
		return nil
	}

	state, remove, ok := stateForHook(*hook)
	select {
	case s.reportLock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.reportLock }()
	if hook.AgentID != "" {
		// A subagent reports only its permission prompt and what follows the
		// answer. It may run in its own worktree, so the session's report
		// keeps its saved workspace.
		report, saved := s.previousReport(agent, hook.SessionID, runtimeSessionKey)
		previous := report.State
		if !saved || !report.trackSubagent(*hook, s.now().UTC()) {
			return nil
		}
		return s.writeReport(report, previous)
	}
	cwd, err := canonicalWorkspacePath(hook.CWD)
	if err == nil {
		if root, gitErr := gitcmd.New().Output(ctx, cwd, "rev-parse", "--show-toplevel"); gitErr == nil {
			if resolved, resolveErr := canonicalWorkspacePath(strings.TrimSpace(string(root))); resolveErr == nil {
				cwd = resolved
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err == nil {
		hook.CWD = cwd
	}
	if remove {
		return s.remove(agent, hook.SessionID, runtimeSessionKey)
	}
	if !ok {
		return nil
	}
	if err == nil {
		backgroundTasks, _ := hook.BackgroundTasks.([]any)
		sessionCrons, _ := hook.SessionCrons.([]any)
		pendingWork := hook.HookEventName == "Stop" && (len(backgroundTasks) > 0 || len(sessionCrons) > 0)
		if pendingWork {
			state = StateWaiting
		}
		report := Report{
			Agent:             agent,
			SessionID:         hook.SessionID,
			RuntimeSessionKey: runtimeSessionKey,
			CWD:               cwd,
			State:             state,
			Continued:         state == StateIdle && (hook.Source == "resume" || hook.Source == "fork"),
			PendingWork:       pendingWork,
		}
		previous, ok := s.previousReport(agent, hook.SessionID, runtimeSessionKey)
		if IsIdlePrompt(*hook) && (!ok || previous.State != StateWorking && previous.State != StateDone) {
			// Claude Code raises idle_prompt after a minute of waiting for
			// input whatever it is waiting for. Only a recorded turn makes
			// it a completion: an unanswered question or permission prompt
			// is still pending, and a session never prompted has no
			// conversation to finish or resume.
			return nil
		}
		report.MainState, report.Prompts = previous.MainState, previous.Prompts
		if state != StateApproval {
			report.MainState = state
		}
		report.trackPrompts(*hook)
		// An ended turn drops denied prompts, and a restarted session has no
		// subagent left to answer one.
		if state == StateDone || hook.HookEventName == "SessionStart" && hook.Source != "compact" {
			report.Prompts = nil
		}
		if len(report.Prompts) > 0 {
			report.State = StateApproval
		}
		report.UpdatedAt = s.now().UTC()
		if ok {
			if hook.HookEventName != "Stop" {
				report.PendingWork = previous.PendingWork
			}
			if state == StateDone && previous.State == StateDone {
				// A completion that is already recorded keeps its original
				// timestamp: idle_prompt follows Stop, and a fresh timestamp
				// would make an acknowledged "done" reappear as new.
				report.UpdatedAt = previous.UpdatedAt
			}
		}
		return s.writeReport(report, previous.State)
	}
	return nil
}

// Record stores state reported directly by a runtime protocol rather than by a
// hook, such as an ACP connection. A repeated completion keeps its original
// timestamp so an acknowledged done does not reappear as new.
func (s *Store) Record(agent, sessionID, runtimeSessionKey, cwd string, state State) error {
	return s.record(agent, sessionID, runtimeSessionKey, cwd, state, time.Time{})
}

// RecordDoneAt records a known completion even when no working report
// separated this turn from the previous one.
func (s *Store) RecordDoneAt(agent, sessionID, runtimeSessionKey, cwd string, at time.Time) error {
	return s.record(agent, sessionID, runtimeSessionKey, cwd, StateDone, at)
}

func (s *Store) record(agent, sessionID, runtimeSessionKey, cwd string, state State, completedAt time.Time) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	agent = strings.ToLower(strings.TrimSpace(agent))
	sessionID = strings.TrimSpace(sessionID)
	runtimeSessionKey = strings.TrimSpace(runtimeSessionKey)
	if agent == "" || sessionID == "" || runtimeSessionKey == "" {
		return nil
	}
	if statePriority(state) == 0 {
		return fmt.Errorf("unknown agent activity state %q", state)
	}
	canonicalCWD, err := canonicalWorkspacePath(cwd)
	if err != nil {
		return err
	}
	s.reportLock <- struct{}{}
	defer func() { <-s.reportLock }()
	report := Report{
		Agent: agent, SessionID: sessionID, RuntimeSessionKey: runtimeSessionKey,
		CWD: canonicalCWD, State: state, UpdatedAt: s.now().UTC(),
	}
	previous, _ := s.previousReport(agent, sessionID, runtimeSessionKey)
	if !completedAt.IsZero() {
		report.UpdatedAt = completedAt.UTC()
	} else if state == StateDone && previous.State == StateDone {
		report.UpdatedAt = previous.UpdatedAt
	}
	return s.writeReport(report, previous.State)
}

// ClearWorking removes a fallback working report once a hook reports the
// turn's outcome. A pending question or approval must survive the hook.
func (s *Store) ClearWorking(ctx context.Context, agent, sessionID, runtimeSessionKey string) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	select {
	case s.reportLock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.reportLock }()
	if report, ok := s.previousReport(agent, sessionID, runtimeSessionKey); ok && report.State == StateWorking {
		return s.remove(agent, sessionID, runtimeSessionKey)
	}
	return nil
}

// Remove deletes one session's report when its runtime protocol ends it.
func (s *Store) Remove(agent, sessionID, runtimeSessionKey string) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	agent = strings.ToLower(strings.TrimSpace(agent))
	sessionID = strings.TrimSpace(sessionID)
	if agent == "" || sessionID == "" {
		return nil
	}
	s.reportLock <- struct{}{}
	defer func() { <-s.reportLock }()
	return s.remove(agent, sessionID, runtimeSessionKey)
}

func (s *Store) remove(agent, sessionID, runtimeSessionKey string) error {
	legacy := s.legacyReportPath(agent, sessionID)
	paths := []string{s.reportPath(agent, sessionID, runtimeSessionKey)}
	var errs []error
	legacyReport, legacyErr := s.readReport(legacy)
	ownsLegacy := legacyErr == nil && legacyReport.RuntimeSessionKey == runtimeSessionKey
	// An empty legacy report holds no activity, so any session may finish deleting it.
	if ownsLegacy || errors.Is(legacyErr, errEmptyReport) {
		paths = append(paths, legacy)
	} else if legacyErr != nil && !errors.Is(legacyErr, os.ErrNotExist) &&
		!errors.Is(legacyErr, errInvalidReport) {
		errs = append(errs, legacyErr)
	}
	removed := false
	for _, path := range paths {
		err := os.Remove(path)
		switch {
		case err == nil:
			removed = true
		case isReportLockError(err):
			// Zero-length reports stay hidden until a scan can delete them.
			writeErr := os.Truncate(path, 0)
			if writeErr != nil {
				if info, statErr := os.Stat(path); statErr == nil && info.Size() == 0 {
					writeErr = nil
				}
			}
			if writeErr != nil {
				errs = append(errs, errors.Join(err, writeErr))
			} else {
				removed = true
			}
		case !errors.Is(err, os.ErrNotExist):
			errs = append(errs, err)
		}
	}
	if removed {
		s.invalidateCache()
		s.stateChanged(agent)
	}
	return errors.Join(errs...)
}

func (s *Store) stateChanged(agent string) {
	if s.OnStateChange != nil {
		s.OnStateChange(agent)
	}
}

// AwaitsPerson reports whether a hook leaves the agent waiting on a person: an
// approval or an answer.
func AwaitsPerson(hook HookEvent) bool {
	state, _, ok := stateForHook(hook)
	return ok && (state == StateApproval || state == StateInput)
}

// IsIdlePrompt reports Claude Code's idle notice, which follows any minute of
// waiting and so says nothing about what the agent waits for.
func IsIdlePrompt(hook HookEvent) bool {
	return hook.HookEventName == "Notification" && hook.NotificationType == "idle_prompt"
}

func (s *Store) SnapshotForWorkspace(cwd string, liveSessionKeys []string) (Snapshot, bool) {
	reports := s.LiveReportsForWorkspace(cwd, liveSessionKeys)
	if len(reports) == 0 {
		return Snapshot{}, false
	}
	slices.SortFunc(reports, func(a, b Report) int {
		if priority := statePriority(b.State) - statePriority(a.State); priority != 0 {
			return priority
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	return Snapshot{State: reports[0].State, UpdatedAt: reports[0].UpdatedAt}, true
}

// LiveReportsForWorkspace returns reports whose canonical worktree and
// runtime-session key match the supplied live inventory, newest first. A report lives until
// its session ends or its runtime session is removed; there is no time-based
// expiry, because a launched agent keeps reporting until it is torn down and
// its hook state must not lapse back to weaker signals in between.
func (s *Store) LiveReportsForWorkspace(cwd string, liveSessionKeys []string) []Report {
	if s == nil || strings.TrimSpace(s.root) == "" || len(liveSessionKeys) == 0 {
		return nil
	}
	target, err := canonicalWorkspacePath(cwd)
	if err != nil {
		return nil
	}
	live := make(map[string]struct{}, len(liveSessionKeys))
	for _, key := range liveSessionKeys {
		if key = strings.TrimSpace(key); key != "" {
			live[key] = struct{}{}
		}
	}
	if len(live) == 0 {
		return nil
	}

	// Reports saved before terminals had their own name can sit beside a newer copy, and an agent started before the upgrade keeps writing the old one.
	type identity struct{ agent, session, runtime string }
	newest := make(map[identity]int)
	reports := make([]Report, 0)
	for _, report := range s.reports() {
		if report.CWD != target {
			continue
		}
		if _, ok := live[report.RuntimeSessionKey]; !ok {
			continue
		}
		id := identity{report.Agent, report.SessionID, report.RuntimeSessionKey}
		if i, ok := newest[id]; ok {
			if report.UpdatedAt.After(reports[i].UpdatedAt) {
				reports[i] = report.Report
			}
			continue
		}
		newest[id] = len(reports)
		reports = append(reports, report.Report)
	}
	slices.SortFunc(reports, func(a, b Report) int {
		if order := b.UpdatedAt.Compare(a.UpdatedAt); order != 0 {
			return order
		}
		if order := strings.Compare(a.Agent, b.Agent); order != 0 {
			return order
		}
		if order := strings.Compare(a.SessionID, b.SessionID); order != 0 {
			return order
		}
		return strings.Compare(a.RuntimeSessionKey, b.RuntimeSessionKey)
	})
	return reports
}

// SameWorkspace reports whether two paths name the same workspace directory
// once made absolute and resolved through symlinks.
func SameWorkspace(a, b string) bool {
	canonicalA, errA := canonicalWorkspacePath(a)
	canonicalB, errB := canonicalWorkspacePath(b)
	return errA == nil && errB == nil && canonicalA == canonicalB
}

func canonicalWorkspacePath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("workspace path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(abs)
	if resolved, resolveErr := filepath.EvalSymlinks(clean); resolveErr == nil {
		return filepath.Clean(resolved), nil
	}
	return clean, nil
}

// RemoveRuntimeSession removes every agent report owned by one launched
// runtime session.
func (s *Store) RemoveRuntimeSession(runtimeSessionKey string) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	runtimeSessionKey = strings.TrimSpace(runtimeSessionKey)
	if runtimeSessionKey == "" {
		return nil
	}
	var errs []error
	for _, report := range s.reports() {
		if report.RuntimeSessionKey != runtimeSessionKey {
			continue
		}
		if err := os.Remove(report.path); err != nil &&
			!errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	s.invalidateCache()
	return errors.Join(errs...)
}

// RetainRuntimeSessions removes every report whose runtime session key is not
// in keep. Startup pruning and the periodic missing-tmux prune delete runtime
// rows without an exit hook, so this is how their reports follow them.
func (s *Store) RetainRuntimeSessions(keep map[string]struct{}) error {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil
	}
	var errs []error
	removed := false
	for _, report := range s.reports() {
		if _, ok := keep[report.RuntimeSessionKey]; ok {
			continue
		}
		err := os.Remove(report.path)
		switch {
		case err == nil:
			removed = true
		case !errors.Is(err, os.ErrNotExist):
			errs = append(errs, err)
		}
	}
	if removed {
		s.invalidateCache()
	}
	return errors.Join(errs...)
}

// ReportsByRuntime takes one read-only snapshot and reports whether every
// report could be read. A store nothing has reported to yet is complete.
func (s *Store) ReportsByRuntime() (map[string][]Report, bool) {
	if s == nil || strings.TrimSpace(s.root) == "" {
		return nil, false
	}
	reports, complete := s.scanReports(false)
	byKey := make(map[string][]Report)
	for _, r := range reports {
		if strings.TrimSpace(r.SessionID) == "" {
			complete = false
			continue
		}
		byKey[r.RuntimeSessionKey] = append(byKey[r.RuntimeSessionKey], r.Report)
	}
	return byKey, complete
}

func (s *Store) reports() []storedReport {
	reports, _ := s.scanReports(true)
	return reports
}

func (s *Store) scanReports(cleanup bool) ([]storedReport, bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	entries, err := os.ReadDir(s.root)
	if err != nil {
		s.clearCacheLocked()
		return nil, errors.Is(err, os.ErrNotExist)
	}
	files := make(map[string]os.FileInfo)
	metadataComplete, emptyLeft := true, false
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			metadataComplete = false
			continue
		}
		if info.Size() == 0 {
			if !cleanup {
				emptyLeft = true
				continue
			}
			// Empty reports have no activity; retry cleanup before reusing the remaining reports' cache.
			_ = os.Remove(filepath.Join(s.root, entry.Name()))
			continue
		}
		files[entry.Name()] = info
	}
	if metadataComplete && sameReportFiles(files, s.cacheFiles) {
		return slices.Clone(s.cacheReports), s.cacheComplete && !emptyLeft
	}

	reports := make([]storedReport, 0, len(entries))
	allRead, cleanupPending := true, false
	for _, entry := range entries {
		if _, ok := files[entry.Name()]; !ok {
			continue
		}
		path := filepath.Join(s.root, entry.Name())
		report, err := s.readReport(path)
		if err != nil {
			allRead = false
			continue
		}
		report.Agent = strings.ToLower(strings.TrimSpace(report.Agent))
		if report.Agent == "" {
			if !cleanup {
				cleanupPending = true
				continue
			}
			if removeErr := os.Remove(path); removeErr == nil ||
				errors.Is(removeErr, os.ErrNotExist) {
				delete(files, entry.Name())
			} else {
				cleanupPending = true
			}
			continue
		}
		reports = append(reports, storedReport{Report: report, path: path})
	}
	s.cacheFiles = files
	if cleanupPending || !metadataComplete {
		s.cacheFiles = nil
	}
	s.cacheReports = slices.Clone(reports)
	s.cacheComplete = allRead
	return reports, allRead && metadataComplete && !cleanupPending && !emptyLeft
}

func (s *Store) invalidateCache() {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.clearCacheLocked()
}

func (s *Store) clearCacheLocked() {
	s.cacheFiles = nil
	s.cacheReports = nil
}

func sameReportFiles(current, cached map[string]os.FileInfo) bool {
	if cached == nil || len(current) != len(cached) {
		return false
	}
	for name, currentInfo := range current {
		cachedInfo, ok := cached[name]
		if !ok || !os.SameFile(currentInfo, cachedInfo) ||
			currentInfo.Size() != cachedInfo.Size() ||
			!currentInfo.ModTime().Equal(cachedInfo.ModTime()) {
			return false
		}
	}
	return true
}

func stateForHook(input HookEvent) (State, bool, bool) {
	switch input.HookEventName {
	case "SessionStart":
		return StateIdle, false, true
	case "UserPromptSubmit":
		return StateWorking, false, true
	case "PreToolUse":
		if isUserInputTool(input.ToolName) {
			return StateInput, false, true
		}
		return StateWorking, false, true
	case "PostToolUse", "PostToolUseFailure", "PreCompact", "PostCompact":
		return StateWorking, false, true
	case "PermissionRequest":
		return StateApproval, false, true
	case "Notification":
		switch input.NotificationType {
		case "permission_prompt":
			return StateApproval, false, true
		case "elicitation_dialog":
			return StateInput, false, true
		case "idle_prompt":
			// Claude Code raises idle_prompt about a minute after a turn
			// ends with nothing pending. It follows Stop and would otherwise
			// flip a finished session from done to input.
			return StateDone, false, true
		default:
			return "", false, false
		}
	case "Stop", "Interrupt":
		return StateDone, false, true
	case "SessionEnd":
		return "", true, true
	default:
		return "", false, false
	}
}

func isUserInputTool(tool string) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "askuserquestion", "request_user_input", "tool_user_input":
		return true
	default:
		return false
	}
}

func statePriority(state State) int {
	switch state {
	case StateApproval:
		return 6
	case StateInput:
		return 5
	case StateWorking:
		return 4
	case StateWaiting:
		return 3
	case StateDone:
		return 2
	case StateIdle:
		return 1
	default:
		return 0
	}
}

func (s *Store) writeReport(report Report, previous State) error {
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	// Reports are rewritten on every activity event, so skip fsync as
	// before. ErrPublished means the report is already visible.
	err = atomicfile.WriteFile(s.reportPath(report.Agent, report.SessionID, report.RuntimeSessionKey), data, atomicfile.WithoutSync())
	if err != nil && !errors.Is(err, atomicfile.ErrPublished) {
		return err
	}
	s.invalidateCache()
	if report.State != previous {
		s.stateChanged(report.Agent)
	}
	return nil
}

func (s *Store) readReport(path string) (Report, error) {
	// Windows opens through os.Root with delete sharing, so this read does not block report cleanup.
	file, err := os.OpenInRoot(s.root, filepath.Base(path))
	if err != nil {
		return Report{}, fmt.Errorf("read report %s: %w", path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return Report{}, fmt.Errorf("read report %s: %w", path, err)
	}
	if len(data) == 0 {
		return Report{}, fmt.Errorf("%w %s", errEmptyReport, path)
	}
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		return Report{}, fmt.Errorf("%w %s: %w", errInvalidReport, path, err)
	}
	if statePriority(report.State) == 0 || report.RuntimeSessionKey == "" ||
		report.CWD == "" || report.UpdatedAt.IsZero() {
		return Report{}, fmt.Errorf("%w %s", errInvalidReport, path)
	}
	cwd, err := canonicalWorkspacePath(report.CWD)
	if err != nil {
		return Report{}, fmt.Errorf("%w %s workspace: %w", errInvalidReport, path, err)
	}
	report.CWD = cwd
	return report, nil
}

// ReportUpdatedAt returns when one terminal last reported a conversation, and
// whether it still has a report. SessionEnd removes the report, so one that
// remains means the conversation had not ended when it last reported.
func (s *Store) ReportUpdatedAt(agent, sessionID, runtimeSessionKey string) (time.Time, bool) {
	report, ok := s.previousReport(agent, sessionID, runtimeSessionKey)
	return report.UpdatedAt, ok
}

// previousReport returns the newest report for one terminal, including one saved under its name from before terminals had their own.
func (s *Store) previousReport(agent, sessionID, runtimeSessionKey string) (Report, bool) {
	report, err := s.readReport(s.reportPath(agent, sessionID, runtimeSessionKey))
	legacy, legacyErr := s.readReport(s.legacyReportPath(agent, sessionID))
	if legacyErr == nil && legacy.RuntimeSessionKey == runtimeSessionKey &&
		(err != nil || legacy.UpdatedAt.After(report.UpdatedAt)) {
		return legacy, true
	}
	return report, err == nil
}

func (s *Store) legacyReportPath(agent, sessionID string) string {
	sum := sha256.Sum256([]byte(agent + "\x00" + sessionID))
	return filepath.Join(s.root, hex.EncodeToString(sum[:])+".json")
}

func (s *Store) reportPath(agent, sessionID, runtimeSessionKey string) string {
	sum := sha256.Sum256([]byte(agent + "\x00" + sessionID + "\x00" + runtimeSessionKey))
	return filepath.Join(s.root, hex.EncodeToString(sum[:])+".json")
}

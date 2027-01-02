package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/daemonclient"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/agentprocess"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/agenthook"
	"go.kenn.io/kit/agentsetup"
	"go.kenn.io/kit/atomicfile"
)

const (
	agentHookSource        = "kenn-forge-agent-activity"
	agentHookMarker        = "--source " + agentHookSource
	roborevHookSuppressEnv = "ROBOREV_AGENT_HOOK_SUPPRESS"
	claudeEntrypointEnv    = "CLAUDE_CODE_ENTRYPOINT"
)

var errAgentHookResponse = errors.New("daemon failed to record agent hook")

func runAgentHookCLI(args []string, stdin io.Reader, stdout io.Writer) error {
	cmd := newAgentHookCommand(stdin, stdout)
	cmd.SetArgs(normalizeSingleDashLongFlags(args))
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	return cmd.Execute()
}

func receiveAgentHook(
	ctx context.Context,
	agent, configPath, source string,
	stdin io.Reader,
	stdout io.Writer,
) error {
	if source != agentHookSource {
		return nil
	}
	integration, err := agenthook.ParseAgent(agent)
	if err == nil {
		var handler agenthook.Handler = agentHookRelay{
			agent:      integration,
			configPath: configPath,
		}
		if insideRoborevAgent(integration) {
			handler = agenthook.NoopHandler{}
		}
		if err := agenthook.Handle(ctx, integration, stdin, stdout, handler); errors.Is(err, errAgentHookResponse) {
			return err
		}
	}
	return nil
}

// insideRoborevAgent reports whether this hook runs inside an agent that
// roborev launched for a review, synthesis, classification, or fix. Those
// sessions are roborev's own work, so Forge hooks stay quiet rather than
// reporting activity, injecting workspace context, or adopting them into
// workspaces.
func insideRoborevAgent(agent agenthook.Agent) bool {
	if strings.TrimSpace(os.Getenv(roborevHookSuppressEnv)) != "" {
		return true
	}
	return agent == agenthook.AgentClaude &&
		strings.EqualFold(strings.TrimSpace(os.Getenv(claudeEntrypointEnv)), "roborev")
}

type agentHookRelay struct {
	agenthook.NoopHandler
	agent      agenthook.Agent
	configPath string
}

func (h agentHookRelay) SessionStart(
	ctx context.Context,
	input agenthook.SessionStartInput,
) (agenthook.SessionStartOutput, error) {
	additionalContext, _ := h.relay(ctx, input.CommonInput)
	return agenthook.SessionStartOutput{AdditionalContext: additionalContext}, nil
}

func (h agentHookRelay) UserPromptSubmit(
	ctx context.Context,
	input agenthook.UserPromptSubmitInput,
) (agenthook.UserPromptSubmitOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.UserPromptSubmitOutput{}, nil
}

func (h agentHookRelay) PreToolUse(
	ctx context.Context,
	input agenthook.PreToolUseInput,
) (agenthook.PreToolUseOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.PreToolUseOutput{}, nil
}

func (h agentHookRelay) PostToolUse(
	ctx context.Context,
	input agenthook.PostToolUseInput,
) (agenthook.PostToolUseOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.PostToolUseOutput{}, nil
}

func (h agentHookRelay) PostToolUseFailure(
	ctx context.Context,
	input agenthook.PostToolUseFailureInput,
) (agenthook.PostToolUseFailureOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.PostToolUseFailureOutput{}, nil
}

func (h agentHookRelay) PermissionRequest(
	ctx context.Context,
	input agenthook.PermissionRequestInput,
) (agenthook.PermissionRequestOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.PermissionRequestOutput{}, nil
}

func (h agentHookRelay) Notification(
	ctx context.Context,
	input agenthook.NotificationInput,
) (agenthook.NotificationOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.NotificationOutput{}, nil
}

func (h agentHookRelay) Stop(
	ctx context.Context,
	input agenthook.StopInput,
) (agenthook.StopOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.StopOutput{}, nil
}

func (h agentHookRelay) Interrupt(
	ctx context.Context,
	input agenthook.InterruptInput,
) (agenthook.InterruptOutput, error) {
	_, _ = h.relay(ctx, input.CommonInput)
	return agenthook.InterruptOutput{}, nil
}

func (h agentHookRelay) SessionEnd(
	ctx context.Context,
	input agenthook.SessionEndInput,
) (agenthook.SessionEndOutput, error) {
	_, err := h.relay(ctx, input.CommonInput)
	return agenthook.SessionEndOutput{}, err
}

func (h agentHookRelay) relay(ctx context.Context, input agenthook.CommonInput) (string, error) {
	daemon, err := daemonclient.Discover(h.configPath, 1500*time.Millisecond)
	if err != nil {
		return "", nil
	}
	var body generated.HookEvent
	if err := json.Unmarshal(input.Raw, &body); err != nil {
		return "", nil
	}
	req, err := generated.NewReceiveAgentHookRequest(ctx, daemon.BaseURL+"/api/v1", &generated.ReceiveAgentHookRequestOptions{
		PathParams: &generated.ReceiveAgentHookPath{Agent: string(h.agent)}, Body: &body,
	})
	if err != nil {
		return "", nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(
		"X-Kenn-Forge-Runtime-Session-Key",
		os.Getenv(agentactivity.RuntimeSessionKeyEnv),
	)
	setExternalAgentHeaders(req.Header)
	resp, err := daemon.Client.Do(req)
	if err != nil {
		return "", nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusInternalServerError {
		var problem generated.ProblemError
		details := []string{resp.Status}
		if err := json.UnmarshalRead(io.LimitReader(resp.Body, 8<<10), &problem); err == nil {
			if problem.Detail != nil && strings.TrimSpace(*problem.Detail) != "" {
				details = append(details, *problem.Detail)
			}
		}
		return "", fmt.Errorf("%w: %s", errAgentHookResponse, strings.Join(details, ": "))
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", nil
	}
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(responseBody) > 1<<20 {
		return "", nil
	}
	var output struct {
		HookOutput *struct {
			HookSpecificOutput struct {
				AdditionalContext string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		} `json:"hook_output"`
	}
	if err := json.Unmarshal(responseBody, &output); err != nil || output.HookOutput == nil {
		return "", nil
	}
	return output.HookOutput.HookSpecificOutput.AdditionalContext, nil
}

// setExternalAgentHeaders tells the daemon what only this process can see about
// an agent Forge did not start: which process it is, and the Herdr pane or
// T3 Code thread it runs in. An agent Forge launched has a runtime key and needs
// none of them.
func setExternalAgentHeaders(header http.Header) {
	if os.Getenv(agentactivity.RuntimeSessionKeyEnv) != "" {
		return
	}
	if agent := agentprocess.Current(); agent.PID != 0 {
		header.Set("X-Kenn-Forge-Agent-Pid", strconv.Itoa(agent.PID))
		header.Set("X-Kenn-Forge-Agent-Start", agent.Start)
	}
	if pane := os.Getenv("HERDR_PANE_ID"); pane != "" {
		header.Set("X-Kenn-Forge-Herdr-Pane", pane)
		header.Set("X-Kenn-Forge-Herdr-Socket", os.Getenv("HERDR_SOCKET_PATH"))
	}
	if thread := os.Getenv("T3CODE_THREAD_ID"); thread != "" {
		header.Set("X-Kenn-Forge-T3code-Thread", thread)
	}
}

func runAgentHookInstall(action string, args []string, stdout io.Writer) error {
	cmd := newAgentHookCommand(strings.NewReader(""), stdout)
	cmd.SetArgs(normalizeSingleDashLongFlags(append([]string{action}, args...)))
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	return cmd.Execute()
}

func selectedAgentHookProfiles(raw string) ([]agenthook.Agent, error) {
	if strings.TrimSpace(raw) != "" {
		agent, err := agenthook.ParseAgent(raw)
		if err != nil {
			return nil, err
		}
		return []agenthook.Agent{agent}, nil
	}
	profiles := agenthook.Profiles()
	agents := make([]agenthook.Agent, 0, len(profiles))
	for _, profile := range profiles {
		agents = append(agents, profile.Agent)
	}
	return agents, nil
}

func installAgentHooks(action, configPath, rawAgent, binary string, dryRun, replace bool, stdout io.Writer) error {
	agents, err := selectedAgentHookProfiles(rawAgent)
	if err != nil {
		return err
	}
	foreign := false
	var errs []error
	if action == "uninstall" {
		target, targetErr := resolveAgentHookTarget(configPath, binary)
		for _, agent := range agents {
			opts := agenthook.InstallOptions{Marker: agentHookMarker}
			if targetErr == nil {
				opts = target.options(agent)
			}
			opts.ReplaceForeign = replace
			operation := agenthook.Uninstall
			if dryRun {
				operation = agenthook.PlanUninstall
			}
			result, err := operation(agent, opts)
			refused := errors.Is(err, agenthook.ErrForeignHook)
			profile, _ := agenthook.LookupProfile(agent)
			if err != nil && (!refused || errors.Is(err, atomicfile.ErrPublished)) {
				if _, writeErr := fmt.Fprintf(stdout, "%s: %v\n", profile.DisplayName, err); writeErr != nil {
					return writeErr
				}
				errs = append(errs, fmt.Errorf("%s: %w", profile.DisplayName, err))
				continue
			}
			if refused && !result.Changed {
				foreign = true
				if err := printForeignHooks(stdout, profile.DisplayName, "pass --replace to remove it as well", result); err != nil {
					return err
				}
				continue
			}
			message := "Removed kenn-forge %s hooks from %s\n"
			if dryRun {
				message = "Would remove kenn-forge %s hooks from %s\n"
				if !result.Changed {
					message = "No kenn-forge %s hooks in %s\n"
				}
			}
			if _, err := fmt.Fprintf(
				stdout,
				message,
				profile.DisplayName,
				result.ConfigPath,
			); err != nil {
				return err
			}
			if refused {
				foreign = true
				if err := printForeignHooks(stdout, profile.DisplayName, "pass --replace to remove it as well", result); err != nil {
					return err
				}
			}
		}
		if foreign {
			errs = append(errs, fmt.Errorf("agent hook uninstall: %w", agenthook.ErrForeignHook))
		}
		return errors.Join(errs...)
	}

	target, err := resolveAgentHookTarget(configPath, binary)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		profile, _ := agenthook.LookupProfile(agent)
		operation := agenthook.Install
		if dryRun {
			operation = agenthook.PlanInstall
		}
		opts := target.options(agent)
		opts.ReplaceForeign = replace
		result, err := operation(agent, opts)
		refused := errors.Is(err, agenthook.ErrForeignHook)
		if err != nil && !refused {
			if _, writeErr := fmt.Fprintf(stdout, "%s: %v\n", profile.DisplayName, err); writeErr != nil {
				return writeErr
			}
			errs = append(errs, fmt.Errorf("%s: %w", profile.DisplayName, err))
			continue
		}
		if refused {
			foreign = true
			if err := printForeignHooks(stdout, profile.DisplayName, "pass --replace to take it over", result); err != nil {
				return err
			}
			continue
		}
		message := "Installed kenn-forge %s hooks in %s\n"
		if dryRun {
			message = "Would install kenn-forge %s hooks in %s\n"
			if !result.Changed {
				message = "kenn-forge %s hooks in %s are already current\n"
			}
		}
		if _, err := fmt.Fprintf(
			stdout,
			message,
			profile.DisplayName,
			result.ConfigPath,
		); err != nil {
			return err
		}
		if !dryRun && agent == agenthook.AgentCodex {
			if _, err := fmt.Fprintln(
				stdout,
				"Open /hooks in Codex once to review and trust the new hook commands.",
			); err != nil {
				return err
			}
		}
	}
	if foreign {
		errs = append(errs, fmt.Errorf("agent hook install: %w", agenthook.ErrForeignHook))
	}
	return errors.Join(errs...)
}

func printForeignHooks(stdout io.Writer, name, hint string, result agenthook.Result) error {
	for _, hook := range result.Foreign {
		manager := ""
		if hook.ManagedBy != "" {
			manager = fmt.Sprintf(" (managed by %q)", hook.ManagedBy)
		}
		if _, err := fmt.Fprintf(stdout, "%s: %q hook %q in %q is not recorded as written by kenn-forge%s; %s\n", name, hook.Event, hook.Command, result.ConfigPath, manager, hint); err != nil {
			return err
		}
	}
	return nil
}

func agentHookStatus(configPath, rawAgent, binary string, stdout io.Writer) error {
	agents, err := selectedAgentHookProfiles(rawAgent)
	if err != nil {
		return err
	}
	target, err := resolveAgentHookTarget(configPath, binary)
	if err != nil {
		return err
	}
	failed := false
	for _, agent := range agents {
		profile, _ := agenthook.LookupProfile(agent)
		result, err := agenthook.PlanInstall(agent, target.options(agent))
		var line string
		if errors.Is(err, agenthook.ErrForeignHook) {
			line = fmt.Sprintf("%s: registration present but not owned by kenn-forge (%s)", profile.DisplayName, result.ConfigPath)
			failed = true
		} else if err != nil {
			line = fmt.Sprintf("%s: unknown: %v", profile.DisplayName, err)
			failed = true
		} else if result.Changed {
			line = fmt.Sprintf("%s: registration needs install (%s)", profile.DisplayName, result.ConfigPath)
		} else {
			line = fmt.Sprintf("%s: registration current (%s)", profile.DisplayName, result.ConfigPath)
		}
		if _, writeErr := fmt.Fprintf(stdout, "%s\n  readiness: unknown (hook loading, trust and execution are not inspected)\n", line); writeErr != nil {
			return writeErr
		}
		if errors.Is(err, agenthook.ErrForeignHook) {
			if err := printForeignHooks(stdout, profile.DisplayName, "install --replace with the same options takes it over", result); err != nil {
				return err
			}
		}
	}
	if failed {
		return agentsetup.ErrNotReady
	}
	return nil
}

type agentHookTarget struct {
	configPath string
	executable string
	home       string
}

func loadAgentConfig(configPath string) (*config.Config, error) {
	cfg, err := config.LoadForLocalClient(configPath)
	if err == nil {
		_, statErr := os.Stat(runtimelock.LockPath(cfg.DataDir))
		if statErr == nil {
			status, readErr := runtimelock.Read(cfg.DataDir)
			if readErr != nil {
				return nil, readErr
			}
			if status.Running {
				return cfg, nil
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return config.LoadPending(configPath)
}

func resolveAgentHookTarget(configPath, binary string) (agentHookTarget, error) {
	cfg, err := loadAgentConfig(configPath)
	if err != nil {
		return agentHookTarget{}, err
	}
	if cfg.DataDirWasRelative() {
		return agentHookTarget{}, errors.New("agent hook install requires an absolute data_dir")
	}
	absoluteConfigPath, err := filepath.Abs(configPath)
	if err != nil {
		return agentHookTarget{}, fmt.Errorf("resolve agent hook config path: %w", err)
	}
	executable := strings.TrimSpace(binary)
	if executable == "" {
		executable, err = os.Executable()
		if err != nil {
			return agentHookTarget{}, fmt.Errorf("resolve kenn-forge executable: %w", err)
		}
	}
	return agentHookTarget{configPath: absoluteConfigPath, executable: executable, home: cfg.DataDir}, nil
}

var codexHookNames = map[agenthook.Event]string{
	agenthook.EventSessionStart:      "Forge session start",
	agenthook.EventUserPromptSubmit:  "Forge prompt submit",
	agenthook.EventPreToolUse:        "Forge before tool use",
	agenthook.EventPostToolUse:       "Forge after tool use",
	agenthook.EventPermissionRequest: "Forge permission request",
	agenthook.EventStop:              "Forge stop",
	agenthook.EventInterrupt:         "Forge interrupt",
	agenthook.EventSessionEnd:        "Forge session end",
}

func (target agentHookTarget) options(agent agenthook.Agent) agenthook.InstallOptions {
	profile, _ := agenthook.LookupProfile(agent)
	hooks := make([]agenthook.Hook, 0, len(profile.SupportedEvents))
	for _, event := range profile.SupportedEvents {
		hooks = append(hooks, agenthook.Hook{
			Event:         event,
			Timeout:       2 * time.Second,
			StatusMessage: codexHookNames[event],
		})
	}
	return agenthook.InstallOptions{
		Executable: target.executable,
		Arguments: []string{
			"agent-hook", "run",
			"--agent", string(agent),
			"--config", target.configPath,
			"--source", agentHookSource,
			"--home", target.home,
		},
		Marker: agentHookMarker,
		Hooks:  hooks,
	}
}

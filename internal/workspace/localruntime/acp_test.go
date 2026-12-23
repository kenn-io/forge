package localruntime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/ptyowner"
)

// recordFixtureResponse logs each answer the fixture receives, so tests can
// tell how many reached the agent.
func recordFixtureResponse(dir, response string) {
	if dir == "" {
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, "responses"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(14)
	}
	_, _ = fmt.Fprintln(file, response)
	_ = file.Close()
}

// This executable fixture is the foreign ACP peer. It verifies the host's
// initialization and workspace handoff before serving streamed turns.
func TestACPStdioHelper(t *testing.T) {
	if os.Getenv("KENN_FORGE_ACP_FIXTURE") != "1" {
		return
	}
	fixtureDir := os.Getenv("KENN_FORGE_ACP_CONTINUE_DIR")
	if fixtureDir != "" {
		_ = os.WriteFile(filepath.Join(fixtureDir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	// Codex reports thread status; other steering agents may not.
	threadStatus := func(kind string) {
		if os.Getenv("KENN_FORGE_ACP_NO_THREAD_STATUS") != "1" {
			fmt.Printf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"session_info_update","_meta":{"codex":{"threadStatus":{"type":%q}}}}}}`+"\n", kind)
		}
	}
	// A late reporter's first status is about a turn it started itself.
	promptThreadStatus := func(kind string) {
		if os.Getenv("KENN_FORGE_ACP_LATE_THREAD_STATUS") != "1" {
			threadStatus(kind)
		}
	}
	waitForParent := func(gate string) {
		if gate == "" {
			return
		}
		if err := os.WriteFile(gate+".ready", nil, 0o600); err != nil {
			os.Exit(15)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(gate); err == nil {
				return
			}
			if time.Now().After(deadline) {
				os.Exit(16)
			}
			time.Sleep(5 * time.Millisecond) //nolint:kennlint // sleeptest: the ACP subprocess polls a parent-controlled file gate for at most five seconds
		}
	}
	scanner := bufio.NewScanner(os.Stdin)
	var promptID jsontext.Value
	promptOpen := false
	elicitationOffered := false
	loadMissed := false
	model, effort := "fast", "low"
	mode := "agent"
	configResponse := func(id jsontext.Value) {
		if os.Getenv("KENN_FORGE_ACP_CODEX") == "1" {
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"fixture-session","configOptions":[{"id":"mode","name":"Mode","type":"select","currentValue":%q,"options":[{"value":"agent","name":"Agent"},{"value":"agent-full-access","name":"Full access"},{"value":"read-only","name":"Read-only"}]}]}}`+"\n", id, mode)
			return
		}
		if os.Getenv("KENN_FORGE_ACP_MODEL_DEPENDENT") == "1" {
			options := fmt.Sprintf(`[{"id":"model","name":"Model","category":"model","type":"select","currentValue":%q,"options":[{"group":"models","name":"Models","options":[{"value":"fast","name":"Fast"},{"value":"deep","name":"Deep"}]}]}]`, model)
			if model == "deep" {
				options = fmt.Sprintf(`[{"id":"model","name":"Model","category":"model","type":"select","currentValue":%q,"options":[{"group":"models","name":"Models","options":[{"value":"fast","name":"Fast"},{"value":"deep","name":"Deep"}]}]},{"id":"effort","name":"Effort","category":"thought_level","type":"select","currentValue":%q,"options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]}]`, model, effort)
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"fixture-session","configOptions":%s}}`+"\n", id, options)
			return
		}
		fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"fixture-session","configOptions":[{"id":"effort","name":"Effort","category":"thought_level","type":"select","currentValue":%q,"options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]},{"id":"model","name":"Model","category":"model","type":"select","currentValue":%q,"options":[{"group":"models","name":"Models","options":[{"value":"fast","name":"Fast"},{"value":"deep","name":"Deep"}]}]}]}}`+"\n", id, effort, model)
	}
	for scanner.Scan() {
		var message struct {
			ID     jsontext.Value `json:"id"`
			Method string         `json:"method"`
			Params jsontext.Value `json:"params"`
			Result jsontext.Value `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil {
			os.Exit(2)
		}
		switch message.Method {
		case "initialize":
			// A slow start keeps the owner's socket closed while the daemon waits.
			if delay, err := time.ParseDuration(os.Getenv("KENN_FORGE_ACP_INITIALIZE_DELAY")); err == nil {
				time.Sleep(delay) //nolint:kennlint // sleeptest: delays the ACP subprocess initialization response to exercise startup cancellation
			}
			if os.Getenv("KENN_FORGE_ACP_BAD_VERSION") == "1" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":999}}`+"\n", message.ID)
				continue
			}
			// A wrapper script that fails explains itself only on stderr.
			if diagnostic := os.Getenv("KENN_FORGE_ACP_EXIT_ON_INITIALIZE"); diagnostic != "" {
				fmt.Fprintln(os.Stderr, diagnostic)
				os.Exit(17)
			}
			if os.Getenv("KENN_FORGE_ACP_CODEX") == "1" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentInfo":{"name":"@agentclientprotocol/codex-acp","version":"fixture"},"agentCapabilities":{"loadSession":true}}}`+"\n", message.ID)
				continue
			}
			var params struct {
				ProtocolVersion    int `json:"protocolVersion"`
				ClientCapabilities struct {
					Elicitation *struct {
						Form *struct{} `json:"form"`
					} `json:"elicitation"`
				} `json:"clientCapabilities"`
			}
			if json.Unmarshal(message.Params, &params) != nil || params.ProtocolVersion != 1 {
				os.Exit(3)
			}
			elicitationOffered = params.ClientCapabilities.Elicitation != nil && params.ClientCapabilities.Elicitation.Form != nil
			sessionCapabilities := "{}"
			if os.Getenv("KENN_FORGE_ACP_LIST") == "1" {
				sessionCapabilities = `{"list":{}}`
			}
			agentInfo := ""
			if os.Getenv("KENN_FORGE_ACP_CLAUDE") == "1" {
				agentInfo = `"agentInfo":{"name":"@agentclientprotocol/claude-agent-acp","version":"fixture"},`
			}
			if version := os.Getenv("KENN_FORGE_ACP_ANTIGRAVITY_VERSION"); version != "" {
				agentInfo = fmt.Sprintf(`"agentInfo":{"name":"Antigravity ACP Server","version":%q},`, version)
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,%s"agentCapabilities":{"loadSession":%t,"mcpCapabilities":{"http":%t},"sessionCapabilities":%s},"_meta":{"steering":{"supported":%t}}}}`+"\n", message.ID, agentInfo, os.Getenv("KENN_FORGE_ACP_NO_LOAD") != "1", os.Getenv("KENN_FORGE_ACP_NO_HTTP") != "1", sessionCapabilities, os.Getenv("KENN_FORGE_ACP_STEERING") == "1")
		case "session/list":
			var params struct {
				CWD    string `json:"cwd"`
				Cursor string `json:"cursor"`
			}
			if json.Unmarshal(message.Params, &params) != nil {
				os.Exit(19)
			}
			cwd, cwdErr := os.Stat(".")
			requested, err := os.Stat(params.CWD)
			if cwdErr != nil || err != nil || !os.SameFile(cwd, requested) {
				os.Exit(19)
			}
			// Like Codex, the first page can be empty with more to follow.
			if params.Cursor == "" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessions":[],"nextCursor":"page-2"}}`+"\n", message.ID)
				continue
			}
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessions":[{"sessionId":"fixture-session","cwd":%q,"title":"Earlier work","updatedAt":"2026-11-20T10:00:00Z"},{"sessionId":"undated-session","cwd":%q},{"sessionId":"newer-session","cwd":%q,"title":"Newer work","updatedAt":"2026-11-21T09:30:00.250Z"}]}}`+"\n", message.ID, params.CWD, params.CWD, params.CWD)
		case "session/new", "session/load":
			if os.Getenv("KENN_FORGE_ACP_EMPTY_SESSION") == "1" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":""}}`+"\n", message.ID)
				continue
			}
			// The session answers only once the test writes to this socket.
			if socket := os.Getenv("KENN_FORGE_ACP_SESSION_AWAITS"); socket != "" {
				conn, err := net.Dial("unix", socket)
				if err == nil {
					_, err = conn.Read(make([]byte, 1))
					_ = conn.Close()
				}
				if err != nil {
					os.Exit(11)
				}
			}
			if details := os.Getenv("KENN_FORGE_ACP_SESSION_ERROR"); details != "" {
				fmt.Fprintln(os.Stderr, "fixture diagnostic before refusing the session")
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Internal error","data":{"details":%q}}}`+"\n", message.ID, details)
				continue
			}
			if fixtureDir != "" {
				file, err := os.OpenFile(filepath.Join(fixtureDir, "sessions"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if err != nil {
					os.Exit(9)
				}
				_, _ = fmt.Fprintln(file, message.Method)
				_ = file.Close()
			}
			// Claude Code stores a session only at its first prompt, so its
			// agent cannot find a session that never received one.
			if message.Method == "session/load" && os.Getenv("KENN_FORGE_ACP_LOAD_NOT_FOUND") == "1" {
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32002,"message":"Resource not found: fixture-session"}}`+"\n", message.ID)
				loadMissed = true
				continue
			}
			if message.Method == "session/load" {
				var params struct {
					SessionID string `json:"sessionId"`
				}
				if json.Unmarshal(message.Params, &params) != nil || params.SessionID != "fixture-session" {
					os.Exit(10)
				}
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"remember"}}}}`)
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"user_message_chunk","content":{"type":"image","mimeType":"image/png","data":"iVBORw0KGgo="}}}}`)
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"restored answer"}}}}`)
				// Commands arrive during the replay, before the load answer.
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review","description":"Review changes"}]}}}`)
			}
			var params struct {
				CWD        string `json:"cwd"`
				MCPServers []any  `json:"mcpServers"`
			}
			if json.Unmarshal(message.Params, &params) != nil || params.MCPServers == nil {
				os.Exit(4)
			}
			cwd, cwdErr := os.Stat(".")
			requested, err := os.Stat(params.CWD)
			if cwdErr != nil || err != nil || !os.SameFile(cwd, requested) {
				os.Exit(4)
			}
			if fixtureDir != "" {
				data, _ := json.Marshal(params.MCPServers)
				_ = os.WriteFile(filepath.Join(fixtureDir, "mcp.json"), data, 0o600)
			}
			// The session that replaces a missed load announces its commands
			// before the client learns its ID.
			if message.Method == "session/new" && loadMissed {
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"fresh","description":"Fresh session command"}]}}}`)
				configResponse(message.ID)
				continue
			}
			configResponse(message.ID)
			if message.Method == "session/new" {
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review","description":"Review changes","input":{"hint":"focus area"}},{"name":"compact","description":"Compact history"}]}}}`)
			}
		case "session/set_config_option":
			var params struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			if json.Unmarshal(message.Params, &params) != nil {
				os.Exit(7)
			}
			if diagnostic := os.Getenv("KENN_FORGE_ACP_EXIT_ON_SET_CONFIG"); diagnostic != "" {
				fmt.Fprintln(os.Stderr, diagnostic)
				os.Exit(18)
			}
			switch params.ConfigID {
			case "model":
				model, effort = params.Value, "low"
			case "mode":
				if os.Getenv("KENN_FORGE_ACP_REJECT_MODE") == "1" {
					fmt.Printf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"mode rejected"}}`+"\n", message.ID)
					continue
				}
				mode = params.Value
			case "effort":
				effort = params.Value
			default:
				os.Exit(8)
			}
			configResponse(message.ID)
		case "session/prompt":
			var params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			if json.Unmarshal(message.Params, &params) != nil || params.SessionID != "fixture-session" || len(params.Prompt) != 1 {
				os.Exit(5)
			}
			if code, err := strconv.Atoi(os.Getenv("KENN_FORGE_ACP_EXIT_ON_PROMPT")); err == nil {
				fmt.Fprintln(os.Stderr, "fixture crashed")
				os.Exit(code)
			}
			if os.Getenv("KENN_FORGE_ACP_ANTIGRAVITY_VERSION") != "" {
				// Antigravity 1.5 takes a prompt sent during a turn as a steer:
				// it answers the running prompt end_turn at once and carries
				// the turn on under the new prompt. "wait" and "adjust" hold
				// the turn open; anything else ends it.
				text := params.Prompt[0].Text
				kind := "prompt:"
				if promptOpen {
					kind = "prompt-steer:"
					fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
				}
				recordFixtureResponse(fixtureDir, kind+text)
				promptID = message.ID
				promptOpen = text == "wait" || text == "adjust"
				fmt.Printf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"reply to %s"}}}}`+"\n", text)
				if !promptOpen {
					fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
				}
				continue
			}
			promptID = message.ID
			fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Hello "}}}}`)
			fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"workspace"}}}}`)
			if params.Prompt[0].Text == "delegate" {
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call","toolCallId":"agent-1","title":"Explore the parser","kind":"think","status":"in_progress","_meta":{"claudeCode":{"toolName":"Agent"}}}}}`)
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call","toolCallId":"child-1","title":"Read parser.go","kind":"read","status":"completed","_meta":{"claudeCode":{"toolName":"Read","parentToolUseId":"agent-1"}}}}}`)
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call","toolCallId":"codex-1","title":"Start subagent reviewer","kind":"other","status":"in_progress","rawInput":{"agentThreadId":"thread-2","agentPath":"reviewer","activityKind":"started"}}}}`)
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call_update","toolCallId":"agent-1","status":"completed"}}}`)
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
			} else if params.Prompt[0].Text == "ask" {
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call","toolCallId":"ask-1","title":"Which color?","kind":"other","status":"pending","_meta":{"claudeCode":{"toolName":"AskUserQuestion"}},"rawInput":{"questions":[{"question":"Which color?","options":[{"label":"Blue"},{"label":"Green"}]}]}}}}`)
				fmt.Println(`{"jsonrpc":"2.0","id":"ask","method":"elicitation/create","params":{"sessionId":"fixture-session","toolCallId":"ask-1","mode":"form","message":"Which color?","requestedSchema":{"type":"object","properties":{"question_0":{"type":"string","oneOf":[{"const":"Blue","title":"Blue"},{"const":"Green","title":"Green"}]},"question_0_custom":{"type":"string","title":"Other"}}}}}`)
			} else if params.Prompt[0].Text == "elicit" {
				if !elicitationOffered {
					os.Exit(11)
				}
				fmt.Println(`{"jsonrpc":"2.0","id":"elicit","method":"elicitation/create","params":{"sessionId":"fixture-session","mode":"form","message":"Pick one","requestedSchema":{"type":"object","title":"Choice","properties":{"choice":{"type":"string","enum":["a","b"]}},"required":["choice"]}}}`)
			} else if params.Prompt[0].Text == "permission" {
				if fixtureDir != "" {
					go func() {
						ticker := time.NewTicker(10 * time.Millisecond)
						defer ticker.Stop()
						for range ticker.C {
							if _, err := os.Stat(filepath.Join(fixtureDir, "continue")); err == nil {
								break
							}
						}
						fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"output while detached"}}}}`)
						_ = os.WriteFile(filepath.Join(fixtureDir, "continued"), nil, 0o600)
					}()
				}
				fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call","toolCallId":"edit","title":"Edit file","status":"pending","content":[{"type":"diff","path":"/tmp/example.txt","oldText":"before","newText":"after"}]}}}`)
				fmt.Println(`{"jsonrpc":"2.0","id":"approval","method":"session/request_permission","params":{"sessionId":"fixture-session","toolCall":{"toolCallId":"edit","title":"Edit file"},"options":[{"optionId":"allow","name":"Allow once","kind":"allow_once"},{"optionId":"deny","name":"Reject","kind":"reject_once"}]}}`)
			} else if params.Prompt[0].Text != "wait" {
				// Like Codex, report the thread going idle when a turn ends.
				promptThreadStatus("active")
				promptThreadStatus("idle")
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
			}
		case "_session/steering":
			var params struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
				Meta struct {
					Steering struct {
						IdleBehavior string `json:"idleBehavior"`
					} `json:"steering"`
				} `json:"_meta"`
			}
			if json.Unmarshal(message.Params, &params) != nil || len(params.Prompt) != 1 || params.Meta.Steering.IdleBehavior != "promptRequired" {
				os.Exit(13)
			}
			recordFixtureResponse(fixtureDir, "steer:"+params.Prompt[0].Text)
			switch params.Prompt[0].Text {
			case "hold":
				// Holds the answer while the host accepts more steers, then refuses.
				waitForParent(os.Getenv("KENN_FORGE_ACP_STEER_GATE"))
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":"failed"}}`+"\n", message.ID)
			case "adjust":
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":"injected"}}`+"\n", message.ID)
			case "finish":
				// The turn ends before the text is taken, so Forge must send it.
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":"promptRequired"}}`+"\n", message.ID)
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
			case "takeover":
				// The agent starts and owns a new turn; the original prompt's
				// completion arrives after the steering answer.
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":"startedNewTurn"}}`+"\n", message.ID)
				waitForParent(os.Getenv("KENN_FORGE_ACP_PROMPT_COMPLETION_GATE"))
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
				waitForParent(os.Getenv("KENN_FORGE_ACP_THREAD_STATUS_GATE"))
				if os.Getenv("KENN_FORGE_ACP_TAKEOVER_IDLE_ONLY") != "1" {
					threadStatus("active")
				}
				go func() {
					waitForParent(os.Getenv("KENN_FORGE_ACP_TAKEOVER_IDLE_GATE"))
					threadStatus("idle")
				}()
			default:
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":"failed"}}`+"\n", message.ID)
			}
		case "session/cancel":
			promptOpen = false
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"cancelled"}}`+"\n", promptID)
		case "":
			if string(message.ID) == `"ask"` {
				recordFixtureResponse(fixtureDir, string(message.Result))
				continue
			}
			if string(message.ID) == `"elicit"` {
				var result struct {
					Action  string `json:"action"`
					Content struct {
						Choice string `json:"choice"`
					} `json:"content"`
				}
				if json.Unmarshal(message.Result, &result) != nil || result.Action != "accept" {
					os.Exit(12)
				}
				recordFixtureResponse(fixtureDir, "elicitation:"+result.Content.Choice)
				fmt.Printf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"chose %s"}}}}`+"\n", result.Content.Choice)
				fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
				continue
			}
			var result struct {
				Outcome struct {
					Outcome  string `json:"outcome"`
					OptionID string `json:"optionId"`
				} `json:"outcome"`
			}
			if json.Unmarshal(message.Result, &result) != nil || string(message.ID) != `"approval"` || result.Outcome.Outcome != "selected" || result.Outcome.OptionID != "allow" {
				os.Exit(6)
			}
			recordFixtureResponse(fixtureDir, "permission:"+result.Outcome.OptionID)
			fmt.Println(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","update":{"sessionUpdate":"tool_call_update","toolCallId":"edit","status":"completed","content":[{"type":"content","content":{"type":"text","text":"Updated file"}}]}}}`)
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", promptID)
		}
	}
	os.Exit(0)
}

func TestACPWorkspaceConversation(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Label: "Chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets})
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	info, err := manager.Launch(t.Context(), "workspace", cwd, "chat")
	require.NoError(t, err)
	assert.Equal(t, LaunchTargetACP, info.Kind)
	assert.Empty(t, info.TmuxSession)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	_, err = manager.ACP("different-workspace", info.Key)
	require.ErrorIs(t, err, ErrSessionNotFound)
	changes, unsubscribe := agent.Subscribe()
	defer unsubscribe()
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "submission-1"}))
	var state ACPState
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for len(state.Permissions) == 0 || len(state.Messages) < 3 {
		select {
		case <-changes:
			data, err := agent.Snapshot()
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(data, &state))
		case <-deadline.C:
			require.FailNow(t, "agent did not request permission")
		}
	}
	require.Len(t, state.Messages, 3)
	assert.Equal(t, "submission-1", state.Messages[0].SubmissionID)
	assert.Equal(t, "Hello workspace", state.Messages[1].Text)
	assert.Equal(t, "pending", state.Messages[2].Status)
	require.Error(t, agent.Command(ACPCommand{Type: "permission", ID: state.Permissions[0].ID, OptionID: "unknown"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "permission", ID: state.Permissions[0].ID, OptionID: "allow"}))
	require.Eventually(t, func() bool {
		data, err := agent.Snapshot()
		if err != nil {
			return false
		}
		_ = json.Unmarshal(data, &state)
		return !state.Busy && state.Messages[2].Status == "completed"
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "permission", ID: "submission-1"}))
	duplicateSnapshot, err := agent.Snapshot()
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(duplicateSnapshot, &state))
	assert.Len(t, state.Messages, 3, "reconnecting must not submit a second turn")
	assert.Empty(t, state.Error)
	// A new browser sees the entire transcript without starting another process.
	another, release := agent.Subscribe()
	defer release()
	<-another
	data, err := agent.Snapshot()
	require.NoError(t, err)
	assert.Contains(t, string(data), "Hello workspace")
	require.NoError(t, manager.SubmitInitialMessage(t.Context(), "workspace", info.Key, "wait", ACPSender{Kind: ACPSenderUser}))
	require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
	require.Eventually(t, func() bool { data, _ := agent.Snapshot(); _ = json.Unmarshal(data, &state); return !state.Busy }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, manager.Stop(t.Context(), "workspace", info.Key))
	assert.Empty(t, manager.ListSessions("workspace"))
}

// The owner is the durable reporter: activity must follow the ACP turn
// signals without any hook, and questions must block the turn until answered.
func TestACPReportsActivityCommandsAndElicitation(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Label: "Chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	activityDir := t.TempDir()
	manager := newACPTestManager(t, Options{Targets: targets, AgentActivityDir: activityDir})
	activity := agentactivity.NewStore(activityDir)
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	info, err := manager.Launch(t.Context(), "workspace", cwd, "chat")
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	reportState := func() agentactivity.State {
		reports := activity.LiveReportsForWorkspace(cwd, []string{info.Key})
		if len(reports) != 1 {
			return ""
		}
		assert.Equal(t, ACPActivityAgent, reports[0].Agent)
		assert.Equal(t, "fixture-session", reports[0].SessionID)
		return reports[0].State
	}
	var state ACPState
	// Conditions run off the test goroutine, so they must not call require.
	snapshot := func() ACPState {
		var current ACPState
		data, err := agent.Snapshot()
		if err == nil {
			err = json.Unmarshal(data, &current)
		}
		if err != nil {
			current.Error = err.Error()
		}
		return current
	}
	require.Eventually(t, func() bool { return reportState() == agentactivity.StateIdle }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { state = snapshot(); return len(state.Commands) == 2 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []ACPCommandInfo{
		{Name: "review", Description: "Review changes", InputHint: "focus area"},
		{Name: "compact", Description: "Compact history"},
	}, state.Commands)

	require.NoError(t, manager.SubmitAgentMessage(t.Context(), "workspace", info.Key, "elicit", ACPSender{Kind: ACPSenderUser}))
	require.Eventually(t, func() bool { state = snapshot(); return len(state.Elicitations) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "Pick one", state.Elicitations[0].Message)
	assert.Equal(t, "Choice", state.Elicitations[0].Schema.Title)
	assert.Equal(t, []string{"choice"}, state.Elicitations[0].Schema.Required)
	assert.Contains(t, state.Elicitations[0].Schema.Properties, "choice")
	require.Eventually(t, func() bool { return reportState() == agentactivity.StateInput }, 5*time.Second, 10*time.Millisecond)
	require.ErrorContains(t, agent.Command(ACPCommand{Type: "elicitation", ID: state.Elicitations[0].ID, Action: "maybe"}), "accept, decline, or cancel")
	require.NoError(t, agent.Command(ACPCommand{Type: "elicitation", ID: state.Elicitations[0].ID, Action: "accept", Content: jsontext.Value(`{"choice":"b"}`)}))
	require.Eventually(t, func() bool {
		state = snapshot()
		return !state.Busy && len(state.Elicitations) == 0 && len(state.Messages) > 0 && strings.HasSuffix(state.Messages[len(state.Messages)-1].Text, "chose b")
	}, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return reportState() == agentactivity.StateDone }, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, manager.SubmitAgentMessage(t.Context(), "workspace", info.Key, "wait", ACPSender{Kind: ACPSenderUser}))
	require.Eventually(t, func() bool { return reportState() == agentactivity.StateWorking }, 5*time.Second, 10*time.Millisecond)
	// A running turn never rejects input: the follow-up waits in the queue.
	require.NoError(t, manager.SubmitAgentMessage(t.Context(), "workspace", info.Key, "while busy", ACPSender{Kind: ACPSenderUser}))
	state = snapshot()
	require.Len(t, state.Queue, 1)
	assert.Equal(t, "while busy", state.Queue[0].Text)
	require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
	require.Eventually(t, func() bool { return reportState() == agentactivity.StateDone }, 5*time.Second, 10*time.Millisecond)
	state = snapshot()
	assert.True(t, state.QueuePaused, "stopping a turn must not start queued work")
	require.Len(t, state.Queue, 1)
	require.NoError(t, agent.Command(ACPCommand{Type: "resume"}))
	require.Eventually(t, func() bool {
		state = snapshot()
		return !state.Busy && len(state.Queue) == 0 && !state.QueuePaused &&
			slices.ContainsFunc(state.Messages, func(m ACPMessage) bool { return m.Role == "user" && m.Text == "while busy" })
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, manager.Stop(t.Context(), "workspace", info.Key))
	require.Eventually(t, func() bool {
		return len(activity.LiveReportsForWorkspace(cwd, []string{info.Key})) == 0
	}, 5*time.Second, 10*time.Millisecond)
}

func TestACPSteersAndDrainsQueuedPrompts(t *testing.T) {
	agent, snapshot := setupACPSteerTakeover(t)
	userTexts := func(state ACPState) []string {
		var texts []string
		for _, message := range state.Messages {
			if message.Role == "user" {
				texts = append(texts, message.Text)
			}
		}
		return texts
	}
	require.True(t, snapshot().SteeringSupported)

	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "queue", Text: "second", ID: "queued"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "queue", Text: "second", ID: "queued"}), "a retried submission is idempotent")
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "adjust", ID: "steer-1"}))
	var state ACPState
	require.Eventually(t, func() bool { state = snapshot(); return !state.Steering }, 5*time.Second, 10*time.Millisecond)
	assert.True(t, state.Busy, "an injected steer belongs to the running turn")
	assert.Equal(t, []string{"wait", "adjust"}, userTexts(state))
	queued := ACPQueuedPrompt{ID: "queued", Text: "second", Sender: ACPSender{Kind: ACPSenderUser}}
	assert.Equal(t, []ACPQueuedPrompt{queued}, state.Queue)

	// A steer the agent refuses was still accepted: it runs as the next prompt.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "refuse", ID: "steer-2"}))
	require.Eventually(t, func() bool { state = snapshot(); return !state.Steering }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []ACPQueuedPrompt{{ID: "steer-2", Text: "refuse", Sender: ACPSender{Kind: ACPSenderUser}}, queued}, state.Queue)
	assert.False(t, state.QueuePaused)
	assert.Empty(t, state.Error)

	// The turn ends before "finish" is taken; it runs next, ahead of the queue.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "finish", ID: "steer-3"}))
	require.Eventually(t, func() bool {
		state = snapshot()
		return !state.Busy && len(state.Queue) == 0 && len(userTexts(state)) == 5
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"wait", "adjust", "finish", "refuse", "second"}, userTexts(state))

	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn-2"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "dropped", ID: "queued-2"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "unqueue", ID: "queued-2"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "unqueue", ID: "queued-2"}), "a repeated removal took effect")
	assert.Empty(t, snapshot().Queue)
	require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
	require.Eventually(t, func() bool { return !snapshot().Busy }, 5*time.Second, 10*time.Millisecond)
}

// Steers accepted while the agent holds an earlier one wait behind it, and a
// refused head takes every steer behind it to the front of the queue in order.
func TestACPSteersWaitBehindTheOneTheAgentHolds(t *testing.T) {
	dir := t.TempDir()
	gate := filepath.Join(dir, "steer-release")
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", dir)
	t.Setenv("KENN_FORGE_ACP_STEER_GATE", gate)
	agent, snapshot := setupACPSteerTakeover(t)
	user := ACPSender{Kind: ACPSenderUser}

	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "queue", Text: "queued", ID: "queued"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "hold", ID: "steer-1"}))
	require.Eventually(t, func() bool {
		_, err := os.Stat(gate + ".ready")
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the agent holds the first steer")
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "second", ID: "steer-2"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "third", ID: "steer-3"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "second", ID: "steer-2"}), "a retried steer is idempotent")
	state := snapshot()
	assert.True(t, state.Steering)
	assert.Equal(t, []ACPQueuedPrompt{
		{ID: "steer-1", Text: "hold", Sender: user},
		{ID: "steer-2", Text: "second", Sender: user},
		{ID: "steer-3", Text: "third", Sender: user},
	}, state.Steers, "steers are accepted at once, oldest first")

	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	require.Eventually(t, func() bool { state = snapshot(); return !state.Steering }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []ACPQueuedPrompt{
		{ID: "steer-1", Text: "hold", Sender: user},
		{ID: "steer-2", Text: "second", Sender: user},
		{ID: "steer-3", Text: "third", Sender: user},
		{ID: "queued", Text: "queued", Sender: user},
	}, state.Queue)
	assert.Empty(t, state.Steers)
	assert.False(t, state.QueuePaused)
	assert.Empty(t, state.Error)
	responses, err := os.ReadFile(filepath.Join(dir, "responses"))
	require.NoError(t, err)
	assert.Equal(t, "steer:hold\n", string(responses), "only the held steer reached the agent")

	require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
	require.Eventually(t, func() bool { return !snapshot().Busy }, 5*time.Second, 10*time.Millisecond)
}

func TestACPSteerTakeover(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statusEnv  string
		idleOnly   bool
		lateStatus bool
	}{
		{name: "idle without active", statusEnv: "KENN_FORGE_ACP_TAKEOVER_IDLE_ONLY", idleOnly: true},
		{name: "late thread status", statusEnv: "KENN_FORGE_ACP_LATE_THREAD_STATUS", lateStatus: true},
		{name: "no thread status", statusEnv: "KENN_FORGE_ACP_NO_THREAD_STATUS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.statusEnv, "1")
			idleGate, promptGate, statusGate := "", "", ""
			if tc.idleOnly || tc.lateStatus {
				idleGate = filepath.Join(t.TempDir(), "idle-release")
				t.Setenv("KENN_FORGE_ACP_TAKEOVER_IDLE_GATE", idleGate)
			}
			if tc.idleOnly {
				promptGate = filepath.Join(t.TempDir(), "prompt-release")
				t.Setenv("KENN_FORGE_ACP_PROMPT_COMPLETION_GATE", promptGate)
			}
			if tc.lateStatus {
				statusGate = filepath.Join(t.TempDir(), "status-release")
				t.Setenv("KENN_FORGE_ACP_THREAD_STATUS_GATE", statusGate)
			}
			agent, snapshot := setupACPSteerTakeover(t)
			if tc.idleOnly {
				// An earlier turn establishes status support before an idle-only takeover.
				require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "hello", ID: "first"}))
				require.Eventually(t, func() bool { return !snapshot().Busy }, 5*time.Second, 10*time.Millisecond)
			}
			require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn"}))
			require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "takeover", ID: "steer"}))
			if tc.idleOnly {
				require.NoError(t, os.WriteFile(promptGate, nil, 0o600))
				// The peer's response must reach the owner before its only idle notification.
				require.Eventually(t, func() bool {
					agent.mu.Lock()
					defer agent.mu.Unlock()
					return agent.external != nil && agent.external.promptDone
				}, 5*time.Second, 10*time.Millisecond, "the owner processed the original prompt completion")
			}
			if tc.lateStatus {
				require.Eventually(t, func() bool { return !snapshot().Busy }, 5*time.Second, time.Millisecond, "the prompt completes first")
				require.NoError(t, os.WriteFile(statusGate, nil, 0o600))
				require.Eventually(t, func() bool { return snapshot().Busy }, 5*time.Second, time.Millisecond, "the late status claims the takeover")
			}
			requireACPTakeoverDrainsQueue(t, agent, snapshot, idleGate)
		})
	}
}

func setupACPSteerTakeover(t *testing.T) (*ACP, func() ACPState) {
	t.Helper()
	t.Setenv("KENN_FORGE_ACP_STEERING", "1")
	agent := newInProcessChat(t).start(nil)
	return agent, func() ACPState { return publishedACPState(t, agent) }
}

func requireACPTakeoverDrainsQueue(t *testing.T, agent *ACP, snapshot func() ACPState, idleGate string) {
	t.Helper()
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "after takeover", ID: "queued"}))
	var state ACPState
	if idleGate != "" {
		require.Eventually(t, func() bool {
			_, err := os.Stat(idleGate + ".ready")
			return err == nil
		}, 5*time.Second, 10*time.Millisecond)
		state = snapshot()
		assert.True(t, state.Busy, "the agent's own turn is still running")
		assert.Equal(t, []ACPQueuedPrompt{{ID: "queued", Text: "after takeover", Sender: ACPSender{Kind: ACPSenderUser}}}, state.Queue, "queued work waits for the agent's turn")
		require.NoError(t, os.WriteFile(idleGate, nil, 0o600))
	}
	require.Eventually(t, func() bool {
		state = snapshot()
		return !state.Busy && len(state.Queue) == 0 && slices.ContainsFunc(state.Messages, func(message ACPMessage) bool { return message.Text == "after takeover" })
	}, 5*time.Second, 10*time.Millisecond)
}

func TestACPMarksSubagentToolCalls(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Label: "Chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets})
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	info, err := manager.Launch(t.Context(), "workspace", cwd, "chat")
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	require.NoError(t, agent.Prompt("delegate", ACPSender{Kind: ACPSenderUser}))
	tools := map[string]ACPMessage{}
	require.Eventually(t, func() bool {
		data, err := agent.Snapshot()
		var state ACPState
		if err != nil || json.Unmarshal(data, &state) != nil || state.Busy {
			return false
		}
		for _, message := range state.Messages {
			if message.Role == "tool" {
				tools[message.ToolCallID] = message
			}
		}
		return len(tools) == 3
	}, 5*time.Second, 10*time.Millisecond)
	assert.True(t, tools["agent-1"].Subagent)
	assert.Equal(t, "completed", tools["agent-1"].Status, "a status update must not drop the subagent marker")
	assert.False(t, tools["child-1"].Subagent)
	assert.Equal(t, "agent-1", tools["child-1"].ParentToolCallID)
	assert.True(t, tools["codex-1"].Subagent)
}

// A bare agent command is found on the PATH the agent's environment sets,
// even when the daemon's PATH does not hold it.
func TestACPAgentCommandResolvesOnItsConfiguredPath(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	bin := t.TempDir()
	require.NoError(t, os.Symlink(executable, filepath.Join(bin, "forge-path-agent")))
	command := []string{"forge-path-agent", "-test.run=^TestACPStdioHelper$"}
	env := map[string]string{"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH")}

	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: command, Env: env}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets})
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	info, err := manager.Launch(t.Context(), "workspace", cwd, "chat")
	require.NoError(t, err)
	assert.Equal(t, LaunchTargetACP, info.Kind)

	_, err = manager.TestACP(t.Context(), command, true, env)
	require.NoError(t, err)
}

func TestACPConnectionProbe(t *testing.T) {
	manager := NewManager(Options{})
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	command := []string{executable, "-test.run=^TestACPStdioHelper$"}
	warning, err := manager.TestACP(t.Context(), command, false, nil)
	require.NoError(t, err)
	assert.Empty(t, warning)
	_, err = manager.TestACP(t.Context(), nil, false, nil)
	require.ErrorContains(t, err, "executable is required")
	_, err = manager.TestACP(t.Context(), []string{filepath.Join(t.TempDir(), "missing-agent")}, false, nil)
	require.Error(t, err)
	withMCP := NewManager(Options{AgentMCPURL: "http://127.0.0.1:12345/agent-mcp", AgentMCPToken: "fixture-token"})
	fixtureDir := t.TempDir()
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", fixtureDir)
	t.Setenv("KENN_FORGE_ACP_NO_HTTP", "1")
	warning, err = withMCP.TestACP(t.Context(), command, false, nil)
	require.NoError(t, err, "Forge MCP tools are optional for an agent without HTTP MCP support")
	assert.Contains(t, warning, "Forge tools are unavailable")
	offered, err := os.ReadFile(filepath.Join(fixtureDir, "mcp.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `[]`, string(offered), "an agent without HTTP MCP support must not be offered HTTP servers")
	degraded, err := startACPSession(t.Context(), command, t.TempDir(), nil, nil, withMCP.agentMCPServers(), nil, nil)
	require.NoError(t, err)
	state := publishedACPState(t, degraded)
	require.NoError(t, degraded.Stop(t.Context()))
	assert.Equal(t, []string{acpNoHTTPMCPNotice}, state.Notices)
	assert.Empty(t, state.Error, "a usable agent without Forge tools is not in an error state")
	t.Setenv("KENN_FORGE_ACP_NO_HTTP", "")
	warning, err = withMCP.TestACP(t.Context(), command, false, nil)
	require.NoError(t, err)
	assert.Empty(t, warning)
	offered, err = os.ReadFile(filepath.Join(fixtureDir, "mcp.json"))
	require.NoError(t, err)
	assert.Contains(t, string(offered), "fixture-token")
	warning, err = withMCP.TestACP(t.Context(), command, true, nil)
	require.NoError(t, err)
	assert.Empty(t, warning)
	offered, err = os.ReadFile(filepath.Join(fixtureDir, "mcp.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `[]`, string(offered), "restricted probes must not offer the Forge endpoint or token")
	t.Setenv("KENN_FORGE_ACP_CONTINUE_DIR", "")
	warning, err = withMCP.TestACP(t.Context(), command, false, nil)
	require.NoError(t, err)
	assert.Empty(t, warning)
	t.Setenv("KENN_FORGE_ACP_BAD_VERSION", "1")
	_, err = manager.TestACP(t.Context(), command, false, nil)
	require.ErrorContains(t, err, "unsupported ACP protocol version")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = manager.TestACP(ctx, command, false, nil)
	require.ErrorIs(t, err, context.Canceled)
}

// A start failure reaches the person launching the chat as the agent's own
// error and diagnostics, as soon as the owner gives up on the agent.
func TestACPLaunchReportsWhyTheAgentFailedToStart(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	command := []string{executable, "-test.run=^TestACPStdioHelper$"}
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: command}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets})

	t.Run("agent refuses the session", func(t *testing.T) {
		t.Setenv("KENN_FORGE_ACP_SESSION_ERROR", "the model gateway returned no models")
		_, err := manager.Launch(t.Context(), "workspace", t.TempDir(), "chat")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "the model gateway returned no models")
		assert.Contains(t, err.Error(), "fixture diagnostic before refusing the session")
		assert.NotContains(t, err.Error(), "deadline exceeded")
	})
	t.Run("agent exits", func(t *testing.T) {
		t.Setenv("KENN_FORGE_ACP_EXIT_ON_INITIALIZE", "agent-wrapper: codex-acp: command not found")
		_, err := manager.Launch(t.Context(), "workspace", t.TempDir(), "chat")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "agent exited with code 17")
		assert.Contains(t, err.Error(), "agent-wrapper: codex-acp: command not found")
	})
	t.Run("agent exits while applying a launch setting", func(t *testing.T) {
		t.Setenv("KENN_FORGE_ACP_EXIT_ON_SET_CONFIG", "fixture: model switch failed")
		_, err := manager.LaunchWithInitialMessage(t.Context(), "workspace", t.TempDir(), "chat", "", map[string]string{"model": "deep"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "restore ACP setting model")
		assert.Contains(t, err.Error(), "fixture: model switch failed")
	})
}

// A sentinel the daemon branches on keeps the owner's explanation.
func TestACPStartErrorKeepsTheMessageOfASentinel(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, recordACPStartError(dir, fmt.Errorf("initialize ACP agent: %w; agent stderr: fixture detail", ErrACPCannotReload)))
	record, err := os.ReadFile(filepath.Join(dir, acpStartErrorFile))
	require.NoError(t, err)
	got := acpStartError(string(record))
	require.ErrorIs(t, got, ErrACPCannotReload)
	assert.Contains(t, got.Error(), "fixture detail")
}

// A caller's own deadline is not the daemon's attach timeout.
func TestACPAttachReportsTheCallersDeadline(t *testing.T) {
	manager := NewManager(Options{ACPSessionsDir: t.TempDir()})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := manager.attachACPOwner(ctx, SessionInfo{Key: "workspace_chat"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.NotContains(t, err.Error(), "did not finish starting within")
	})
}

// A detached descendant that inherited the agent's stderr cannot keep the
// pipe open after the agent exits.
func TestACPStderrClosesAfterTheAgentExits(t *testing.T) {
	read, write, err := os.Pipe()
	require.NoError(t, err)
	defer write.Close() // the descendant's copy stays open
	tail := &acpStderrTail{out: io.Discard, done: make(chan struct{})}
	exited := make(chan struct{})
	go tail.drain(read, exited)
	_, err = write.WriteString("last words\n")
	require.NoError(t, err)
	close(exited)
	select {
	case <-tail.done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "stderr pipe stayed open after the agent exited")
	}
	assert.Equal(t, "last words", tail.String())
}

func TestACPRemembersSettingsPerClientAndHost(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	command := []string{executable, "-test.run=^TestACPStdioHelper$"}
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: command}, {Key: "other", Protocol: "acp", Command: command}}, nil, nil)
	preferences := filepath.Join(t.TempDir(), "preferences.json")
	first := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: preferences})
	cwd := t.TempDir()
	info, err := first.Launch(t.Context(), "first", cwd, "chat")
	require.NoError(t, err)
	agent, err := first.ACP("first", info.Key)
	require.NoError(t, err)
	require.NoError(t, agent.Command(ACPCommand{Type: "config", ID: "model", Value: "deep"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "config", ID: "effort", Value: "high"}))
	require.ErrorContains(t, agent.Command(ACPCommand{Type: "config", ID: "model", Value: "unknown"}), "offered by the agent")
	first.Shutdown()
	for _, tc := range []struct{ name, path, target, model, effort string }{
		{"another workspace after restart", preferences, "chat", "deep", "high"},
		{"another client", preferences, "other", "fast", "low"},
		{"another host", filepath.Join(t.TempDir(), "preferences.json"), "chat", "fast", "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: tc.path})
			info, err := manager.Launch(t.Context(), "second", cwd, tc.target)
			require.NoError(t, err)
			agent, err := manager.ACP("second", info.Key)
			require.NoError(t, err)
			data, err := agent.Snapshot()
			require.NoError(t, err)
			var state ACPState
			require.NoError(t, json.Unmarshal(data, &state))
			require.Len(t, state.ConfigOptions, 2)
			assert.Equal(t, tc.effort, state.ConfigOptions[0].CurrentValue)
			assert.Equal(t, tc.model, state.ConfigOptions[1].CurrentValue)
		})
	}
}

type testWriteCloser struct{ io.Writer }

func (testWriteCloser) Close() error { return nil }

func TestACPPromptAcknowledgesOnlyAfterWrite(t *testing.T) {
	failedReader, failedWriter := io.Pipe()
	require.NoError(t, failedReader.Close())
	agent := &ACP{
		stdin: failedWriter, done: make(chan struct{}),
		subscribers: make(map[chan struct{}]struct{}),
		state:       ACPState{Connected: true},
	}

	peerReader, peerWriter := io.Pipe()
	t.Cleanup(func() { _ = peerWriter.Close(); _ = peerReader.Close() })
	agent.client = acpsdk.NewClientSideConnection(agent, agent, peerReader)
	// A failed write is not acknowledged as sent, but the accepted prompt
	// waits at the head of the queue instead of failing.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "retry me", ID: "submission"}))
	assert.Empty(t, agent.state.Messages)
	state := publishedACPState(t, agent)
	assert.True(t, state.QueuePaused)
	assert.NotEmpty(t, state.Error)
	assert.Equal(t, []ACPQueuedPrompt{{ID: "submission", Text: "retry me", Sender: ACPSender{Kind: ACPSenderUser}}}, state.Queue)

	var written bytes.Buffer
	agent.mu.Lock()
	agent.stdin = testWriteCloser{Writer: &written}
	agent.mu.Unlock()
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "retry me", ID: "submission"}), "a retry is the same submission")
	require.NoError(t, agent.Command(ACPCommand{Type: "resume"}))
	require.Eventually(t, func() bool { return len(publishedACPState(t, agent).Messages) == 1 }, 5*time.Second, 10*time.Millisecond)
	agent.mu.Lock()
	defer agent.mu.Unlock()
	assert.Equal(t, "submission", agent.state.Messages[0].SubmissionID)
	assert.Contains(t, written.String(), `"method":"session/prompt"`)
	close(agent.done)
}

func TestACPPromptPrecedesConcurrentOutput(t *testing.T) {
	reader, writer := io.Pipe()
	agent := &ACP{
		stdin: writer, done: make(chan struct{}),
		subscribers: make(map[chan struct{}]struct{}),
		state:       ACPState{Connected: true, Messages: []ACPMessage{{Role: "assistant", Text: "old answer"}}},
	}
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close(); close(agent.done) })
	peerReader, peerWriter := io.Pipe()
	t.Cleanup(func() { _ = peerWriter.Close(); _ = peerReader.Close() })
	agent.client = acpsdk.NewClientSideConnection(agent, agent, peerReader)
	sent := make(chan error, 1)
	go func() { sent <- agent.Command(ACPCommand{Type: "prompt", Text: "new question", ID: "new-submission"}) }()
	// The write has started but cannot complete while only one byte is read.
	_, err := reader.Read(make([]byte, 1))
	require.NoError(t, err)
	require.NoError(t, agent.SessionUpdate(t.Context(), acpsdk.SessionNotification{Update: acpsdk.SessionUpdate{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{Content: acpsdk.TextBlock("new answer")}}}))
	_, err = bufio.NewReader(reader).ReadString('\n')
	require.NoError(t, err)
	require.NoError(t, <-sent)
	// The unfinished answer is held until the agent goes quiet.
	var state ACPState
	require.Eventually(t, func() bool {
		data, err := agent.Snapshot()
		return err == nil && json.Unmarshal(data, &state) == nil && len(state.Messages) == 3
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "old answer", state.Messages[0].Text)
	assert.Equal(t, "new question", state.Messages[1].Text)
	assert.Equal(t, "new-submission", state.Messages[1].SubmissionID)
	assert.Equal(t, "new answer", state.Messages[2].Text)
}

func TestACPStopClosesStdoutReader(t *testing.T) {
	executable, err := os.Executable()
	require.NoError(t, err)
	stdinReader, stdinWriter := io.Pipe()
	stdoutReader, stdoutWriter := io.Pipe()
	t.Cleanup(func() {
		_ = stdinReader.Close()
		_ = stdoutWriter.Close()
	})
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestACPStdioHelper$")
	cmd.Env = append(os.Environ(), "KENN_FORGE_ACP_FIXTURE=1")
	cmd.Stdin = stdinReader
	require.NoError(t, cmd.Start())
	agent := &ACP{
		cmd: cmd, stdin: stdinWriter, stdout: stdoutReader, done: make(chan struct{}),
		subscribers: make(map[chan struct{}]struct{}),
		exitCode:    -1,
	}
	agent.client = acpsdk.NewClientSideConnection(agent, agent, stdoutReader)
	go agent.wait()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, agent.Stop(ctx))
}

func TestACPStopTrustsWaiterWhenKillFails(t *testing.T) {
	newAgent := func() *ACP {
		stdinReader, stdinWriter := io.Pipe()
		stdoutReader, stdoutWriter := io.Pipe()
		t.Cleanup(func() {
			_ = stdinReader.Close()
			_ = stdoutWriter.Close()
		})
		return &ACP{
			cmd: &exec.Cmd{}, stdin: stdinWriter, stdout: stdoutReader, done: make(chan struct{}),
			kill: func(*os.Process) error { return errors.New("TerminateProcess: Access is denied.") },
		}
	}

	exited := newAgent()
	close(exited.done)
	require.NoError(t, exited.Stop(t.Context()), "a confirmed exit is a successful stop")

	pending := newAgent()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, pending.Stop(ctx), context.Canceled)
}

func TestACPReportsNaturalExitCode(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_EXIT_ON_PROMPT", "7")
	executable, err := os.Executable()
	require.NoError(t, err)
	exits := make(chan SessionInfo, 1)
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets, OnSessionExit: func(info SessionInfo) { exits <- info }})
	info, err := manager.Launch(t.Context(), "workspace", t.TempDir(), "chat")
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	// Exit only after attachment, so this checks exit reporting rather than
	// racing the owner startup against a fixture timer.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "exit"}))
	select {
	case info := <-exits:
		require.NotNil(t, info.ExitCode)
		assert.Equal(t, 7, *info.ExitCode)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "ACP exit was not reported")
	}
}

func TestACPRestoresOptionsIntroducedBySavedModel(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_MODEL_DEPENDENT", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	preferences := filepath.Join(t.TempDir(), "preferences.json")
	require.NoError(t, os.WriteFile(preferences, []byte(`{"chat":{"model":"deep","effort":"high"}}`), 0o600))
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: preferences})
	info, err := manager.Launch(t.Context(), "workspace", t.TempDir(), "chat")
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.Equal(t, "deep", acpOptionValue(t, agent, "model"))
	assert.Equal(t, "high", acpOptionValue(t, agent, "effort"))
}

func TestACPConcurrentSessionsMergeRememberedOptions(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	command := []string{executable, "-test.run=^TestACPStdioHelper$"}
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: command}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: filepath.Join(t.TempDir(), "preferences.json")})
	firstInfo, err := manager.Launch(t.Context(), "first", t.TempDir(), "chat")
	require.NoError(t, err)
	secondInfo, err := manager.Launch(t.Context(), "second", t.TempDir(), "chat")
	require.NoError(t, err)
	first, err := manager.ACP("first", firstInfo.Key)
	require.NoError(t, err)
	second, err := manager.ACP("second", secondInfo.Key)
	require.NoError(t, err)
	configured := make(chan error, 2)
	go func() { configured <- first.Command(ACPCommand{Type: "config", ID: "model", Value: "deep"}) }()
	go func() { configured <- second.Command(ACPCommand{Type: "config", ID: "effort", Value: "high"}) }()
	require.NoError(t, <-configured)
	require.NoError(t, <-configured)

	thirdInfo, err := manager.Launch(t.Context(), "third", t.TempDir(), "chat")
	require.NoError(t, err)
	third, err := manager.ACP("third", thirdInfo.Key)
	require.NoError(t, err)
	assert.Equal(t, "deep", acpOptionValue(t, third, "model"))
	assert.Equal(t, "high", acpOptionValue(t, third, "effort"))
}

func TestACPLaunchOptionsApplyToTheirChatOnly(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_MODEL_DEPENDENT", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	preferences := filepath.Join(t.TempDir(), "preferences.json")
	remembered := []byte(`{"chat":{"model":"fast"}}`)
	require.NoError(t, os.WriteFile(preferences, remembered, 0o600))
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: preferences})

	// Effort exists only once the deep model is chosen, so it applies after the model.
	info, err := manager.LaunchWithInitialMessage(t.Context(), "workspace", t.TempDir(), "chat", "", map[string]string{"model": "deep", "effort": "high"})
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.Equal(t, "deep", acpOptionValue(t, agent, "model"))
	assert.Equal(t, "high", acpOptionValue(t, agent, "effort"))
	assert.Empty(t, acpNotices(t, agent))

	saved, err := os.ReadFile(preferences)
	require.NoError(t, err)
	assert.JSONEq(t, string(remembered), string(saved), "launch options are not remembered")
	plainInfo, err := manager.Launch(t.Context(), "other", t.TempDir(), "chat")
	require.NoError(t, err)
	plain, err := manager.ACP("other", plainInfo.Key)
	require.NoError(t, err)
	assert.Equal(t, "fast", acpOptionValue(t, plain, "model"))
}

func TestACPLaunchOptionTheAgentDoesNotOfferIsNoted(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	targets := ResolveLaunchTargets([]config.Agent{{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: filepath.Join(t.TempDir(), "preferences.json")})

	info, err := manager.LaunchWithInitialMessage(t.Context(), "workspace", t.TempDir(), "chat", "", map[string]string{"model": "retired", "effort": "high"})
	require.NoError(t, err)
	agent, err := manager.ACP("workspace", info.Key)
	require.NoError(t, err)
	assert.Equal(t, "high", acpOptionValue(t, agent, "effort"))
	assert.Equal(t, []string{`The agent doesn't offer "retired" for Model, so this chat uses its default.`}, acpNotices(t, agent))
}

func TestACPLaunchOptionsRequireAnACPTarget(t *testing.T) {
	targets := ResolveLaunchTargets([]config.Agent{{Key: "worker", Command: []string{"worker"}}}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets})
	_, err := manager.LaunchWithInitialMessage(t.Context(), "workspace", t.TempDir(), "worker", "", map[string]string{"model": "deep"})
	require.ErrorContains(t, err, "takes no ACP options")
}

func TestACPReloadKeepsTheChatsConfirmedLaunchOptions(t *testing.T) {
	saved := &acpSavedSession{State: ACPState{ConfigOptions: []ACPConfigOption{
		{ID: "model", Type: "select", CurrentValue: "fast"},
		{ID: "effort", Type: "select", CurrentValue: "low"},
	}}}
	launch := map[string]string{"model": "deep", "mode": "plan"}
	assert.Equal(t, map[string]string{"model": "fast", "mode": "plan"}, savedLaunchOptions(launch, saved),
		"a model changed in the chat survives its reload; options the chat never reported keep the launch value")
	assert.Equal(t, map[string]string{"model": "deep", "mode": "plan"}, launch)
	assert.Equal(t, launch, savedLaunchOptions(launch, nil))
}

func TestProbeACPOptionsReflectsTheChosenModel(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_MODEL_DEPENDENT", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	targets := ResolveLaunchTargets([]config.Agent{
		{Key: "chat", Protocol: "acp", Command: []string{executable, "-test.run=^TestACPStdioHelper$"}},
		{Key: "worker", Command: []string{"worker"}},
	}, nil, nil)
	manager := newACPTestManager(t, Options{Targets: targets, ACPPreferencesPath: filepath.Join(t.TempDir(), "preferences.json")})

	ids := func(options []ACPConfigOption) []string {
		result := make([]string, 0, len(options))
		for _, option := range options {
			result = append(result, option.ID)
		}
		return result
	}
	options, err := manager.ProbeACPOptions(t.Context(), "chat", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"model"}, ids(options))
	options, err = manager.ProbeACPOptions(t.Context(), "chat", map[string]string{"model": "deep"})
	require.NoError(t, err)
	assert.Equal(t, []string{"model", "effort"}, ids(options))
	assert.Equal(t, "deep", options[0].CurrentValue)

	_, err = manager.ProbeACPOptions(t.Context(), "worker", nil)
	require.ErrorContains(t, err, "not an ACP agent")
}

func acpNotices(t *testing.T, agent ACPChat) []string {
	t.Helper()
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	return state.Notices
}

func acpOptionValue(t *testing.T, agent interface{ Snapshot() ([]byte, error) }, id string) string {
	t.Helper()
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	for _, option := range state.ConfigOptions {
		if option.ID == id {
			return option.CurrentValue
		}
	}
	require.FailNow(t, "ACP option was not returned", id)
	return ""
}

const acpStartTimeoutDivisor = 4

func TestACPOwnerHelper(t *testing.T) {
	if os.Getenv("KENN_FORGE_ACP_OWNER_FIXTURE") != "1" {
		return
	}
	if os.Getenv("KENN_FORGE_ACP_SHORT_START_TIMEOUTS") == "1" {
		acpHandshakeTimeout /= acpStartTimeoutDivisor
		acpSettingsRestoreTimeout /= acpStartTimeoutDivisor
	}
	if fixtureDir := os.Getenv("KENN_FORGE_ACP_CONTINUE_DIR"); fixtureDir != "" {
		_ = os.WriteFile(filepath.Join(fixtureDir, "owner-pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	err := RunACPOwner(ctx, os.Args[len(os.Args)-1])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func newACPTestManager(t *testing.T, options Options, fixtures ...*TmuxRuntimeFixture) *Manager {
	t.Helper()
	t.Setenv("KENN_FORGE_ACP_OWNER_FIXTURE", "1")
	executable, err := os.Executable()
	require.NoError(t, err)
	if options.ACPSessionsDir == "" {
		options.ACPSessionsDir = filepath.Join(t.TempDir(), "acp")
	}
	options.ACPOwnerCommand = []string{executable, "-test.run=^TestACPOwnerHelper$", "--"}
	var fixture *TmuxRuntimeFixture
	if len(fixtures) > 0 {
		fixture = fixtures[0]
	}
	if fixture == nil {
		fixture = NewTmuxRuntimeFixture(t, nil)
	}
	command := fixture.ServerCommand
	// A nil tmux command in ResolveLaunchTargets discovers the live default
	// server. ACP tests must select a private server explicitly or use ptyowner.
	options.Targets = slices.Clone(options.Targets)
	for i := range options.Targets {
		if options.Targets[i].Kind == LaunchTargetShell && len(command) == 0 {
			options.Targets[i].Available = false
		}
	}
	if options.PtyOwnerRuntime == nil {
		options = withTestPtyOwnerRuntime(t, options)
	}
	manager := fixture.NewManager(command, options)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
		defer cancel()
		paths, err := filepath.Glob(filepath.Join(options.ACPSessionsDir, "*", "config.json"))
		require.NoError(t, err)
		for _, path := range paths {
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var cfg acpOwnerConfig
			require.NoError(t, json.Unmarshal(data, &cfg))
			err = manager.Stop(ctx, cfg.Info.WorkspaceID, cfg.Info.Key)
			if errors.Is(err, ErrSessionNotFound) {
				if manager.Exited(cfg.Info.Key) {
					// Natural exit already stopped the agent; its owner may still be closing the socket.
					err = nil
				} else {
					err = manager.StopDormantACP(ctx, cfg.Info.WorkspaceID, cfg.Info.Key)
				}
			}
			assert.NoError(t, err)
			assert.NoError(t, options.PtyOwnerRuntime.Stop(ctx, cfg.Info.Key))
		}
		ptyowner.RemoveSocketDirs(options.ACPSessionsDir)
	})
	return manager
}

// The owner keeps the whole transcript. The initial snapshot carries a recent
// window, and earlier messages page in before stable entry IDs.
func TestACPSnapshotWindowsAndHistoryPagesTheWholeTranscript(t *testing.T) {
	messages := make([]ACPMessage, 250)
	for i := range messages {
		messages[i] = ACPMessage{Role: "assistant", Text: fmt.Sprintf("m%d", i)}
	}
	agent := &ACP{state: ACPState{Messages: messages}}

	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	assert.Equal(t, 250, state.MessageCount)
	assert.Equal(t, 50, state.MessageOffset)
	require.Len(t, state.Messages, acpMessageWindow)
	assert.Equal(t, "m50", state.Messages[0].Text)
	assert.Equal(t, "m249", state.Messages[len(state.Messages)-1].Text)
	assert.Len(t, agent.state.Messages, 250, "the owner must keep every message")

	page := func(before, limit int) ACPHistory {
		t.Helper()
		beforeID := ""
		if before >= 0 && before < len(agent.state.Messages) {
			beforeID = agent.state.Messages[before].ID
		}
		data, err := agent.History(beforeID, limit)
		require.NoError(t, err)
		var frame map[string]ACPHistory
		require.NoError(t, json.Unmarshal(data, &frame))
		return frame["history"]
	}
	earlier := page(state.MessageOffset, 0)
	assert.Equal(t, 0, earlier.Offset)
	require.Len(t, earlier.Messages, 50)
	assert.Equal(t, "m0", earlier.Messages[0].Text)
	assert.Equal(t, "m49", earlier.Messages[49].Text)

	middle := page(200, 30)
	assert.Equal(t, 170, middle.Offset)
	require.Len(t, middle.Messages, 30)
	assert.Equal(t, "m170", middle.Messages[0].Text)

	assert.Equal(t, 250-acpHistoryPage, page(1000, 0).Offset, "a past-the-end cursor pages from the end")
	assert.Empty(t, page(0, 10).Messages)
}

// A message that is still entirely held is not part of the published
// transcript, so the count and pages agree with what clients have seen.
func TestACPWindowCountsOnlyPublishedMessages(t *testing.T) {
	agent := &ACP{state: ACPState{Messages: []ACPMessage{{Role: "user", Text: "question"}, {Role: "assistant", Text: "held"}}}, heldBytes: len("held")}
	data, err := agent.Snapshot()
	require.NoError(t, err)
	var state ACPState
	require.NoError(t, json.Unmarshal(data, &state))
	assert.Equal(t, 1, state.MessageCount)
	assert.Equal(t, 0, state.MessageOffset)
	require.Len(t, state.Messages, 1)

	data, err = agent.History("", 10)
	require.NoError(t, err)
	var frame map[string]ACPHistory
	require.NoError(t, json.Unmarshal(data, &frame))
	require.Len(t, frame["history"].Messages, 1)
	assert.Equal(t, "question", frame["history"].Messages[0].Text)
}

// A stopped or failed prompt ends a takeover turn too, instead of waiting for
// an idle thread status that may never come.
func TestACPStoppedPromptEndsATakeoverTurn(t *testing.T) {
	for name, result := range map[string]acpTurnResult{
		"cancelled": {stopReason: acpsdk.StopReasonCancelled},
		"failed":    {err: errors.New("agent failed")},
	} {
		t.Run(name, func(t *testing.T) {
			agent := newDetachedACP(t)
			agent.state.Busy, agent.state.Stopping = true, true
			agent.state.Queue = []ACPQueuedPrompt{{ID: "queued", Text: "next"}}
			agent.external = &acpExternalTurn{}
			completed := make(chan acpTurnResult, 1)
			completed <- result
			agent.finishTurn(completed)

			agent.mu.Lock()
			defer agent.mu.Unlock()
			assert.Nil(t, agent.external)
			assert.False(t, agent.state.Busy)
			assert.False(t, agent.state.Stopping)
			assert.True(t, agent.state.QueuePaused, "queued work still waits after a stop")
			assert.Len(t, agent.state.Queue, 1)
		})
	}
}

func TestACPRestoredImageQueuePausesWhenAgentDoesNotSupportImages(t *testing.T) {
	assert := assert.New(t)
	agent := newDetachedACP(t)
	var written bytes.Buffer
	agent.stdin = testWriteCloser{&written}
	queued := ACPQueuedPrompt{ID: "saved-image", Sender: ACPSender{Kind: ACPSenderUser}, Images: []ACPContent{{Type: "image", MimeType: "image/png", Data: "aW1hZ2U="}}}
	agent.restoreTranscriptLocked(ACPState{Queue: []ACPQueuedPrompt{queued}})
	// Resume the restored queue against the current agent's capabilities.
	agent.state.QueuePaused = false
	agent.drain()

	state := publishedACPState(t, agent)
	assert.True(state.QueuePaused)
	refused := queued
	refused.Refused = "this agent does not accept image prompts"
	assert.Equal([]ACPQueuedPrompt{refused}, state.Queue)
	assert.Empty(state.Error, "the prompt reports its own failure")
	assert.False(state.Busy)
	assert.Empty(written.String(), "unsupported images must not reach the agent")
}

func TestACPImagePrompts(t *testing.T) {
	for _, mode := range []string{"send", "queue", "steer"} {
		t.Run(mode, func(t *testing.T) {
			assert := assert.New(t)
			peerReader, peerWriter := io.Pipe()
			t.Cleanup(func() { _ = peerWriter.Close(); _ = peerReader.Close() })
			var written bytes.Buffer
			agent := &ACP{imagesSupported: true, stdin: testWriteCloser{Writer: &written}, done: make(chan struct{}), subscribers: make(map[chan struct{}]struct{}), state: ACPState{Connected: true}}
			agent.client = acpsdk.NewClientSideConnection(agent, agent, peerReader)
			var command ACPCommand
			require.NoError(t, json.Unmarshal([]byte(`{"type":"prompt","id":"image-prompt","images":[{"type":"image","mimeType":"image/png","data":"aW1hZ2U=","name":"screenshot.png"}]}`), &command))
			command.Mode = mode
			if mode == "queue" {
				agent.state.Busy = true
			}
			if mode == "steer" {
				agent.state.Busy = true
				agent.state.SteeringSupported = true
				hostReader, hostWriter := io.Pipe()
				agent.stdin = hostWriter
				t.Cleanup(func() { _ = hostReader.Close(); _ = hostWriter.Close() })
				received := make(chan []byte, 1)
				go func() {
					line, _ := bufio.NewReader(hostReader).ReadBytes('\n')
					var request struct {
						ID jsontext.Value `json:"id"`
					}
					_ = json.Unmarshal(line, &request)
					_, _ = fmt.Fprintf(peerWriter, `{"jsonrpc":"2.0","id":%s,"result":{"outcome":"injected"}}`+"\n", request.ID)
					received <- line
				}()
				require.NoError(t, agent.Command(command))
				assert.Contains(string(<-received), `"method":"_session/steering"`)
				require.Eventually(t, func() bool { return !publishedACPState(t, agent).Steering }, 5*time.Second, 10*time.Millisecond)
			} else {
				require.NoError(t, agent.Command(command))
				if mode == "queue" {
					require.Len(t, agent.state.Queue, 1)
					assert.Equal(command.Images, agent.state.Queue[0].Images)
					agent.mu.Lock()
					agent.state.Busy = false
					agent.mu.Unlock()
					agent.drain()
				}
				assert.Contains(written.String(), `"type":"image"`)
				assert.Contains(written.String(), `"data":"aW1hZ2U="`)
			}
			require.Len(t, agent.state.Messages, 1)
			assert.Equal(command.Images, agent.state.Messages[0].Images)
			require.NoError(t, agent.Command(command), "the identical image retry is acknowledged")
			changed := command
			changed.Images = []ACPContent{{Type: "image", MimeType: "image/png", Data: "bmV3"}}
			require.ErrorContains(t, agent.Command(changed), "submission ID already belongs to another message")
			close(agent.done)
		})
	}
}

type silentChat struct{ ACPChat }

func (silentChat) Command(ACPCommand) error       { return nil }
func (silentChat) Prompt(string, ACPSender) error { return nil }

// Only prompts and replies to the agent count as input to a chat; paging,
// settings and turn control do not.
func TestObservedACPReportsOnlyPromptsAndReplies(t *testing.T) {
	t.Parallel()
	typed := 0
	chat := observedACP{ACPChat: silentChat{}, typed: func() { typed++ }}
	for _, command := range []string{"config", "unqueue", "resume", "cancel"} {
		require.NoError(t, chat.Command(ACPCommand{Type: command}))
	}
	assert.Zero(t, typed)
	for _, command := range []string{"prompt", "permission", "elicitation"} {
		require.NoError(t, chat.Command(ACPCommand{Type: command}))
	}
	require.NoError(t, chat.Prompt("go", ACPSender{}))
	assert.Equal(t, 4, typed)
}

func codexACPFixtureCommand(t *testing.T) []string {
	t.Helper()
	executable, err := os.Executable()
	require.NoError(t, err)
	data, err := os.ReadFile(executable)
	require.NoError(t, err)
	name := "codex-acp"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	adapter := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(adapter, data, 0o700))
	return []string{adapter, "-test.run=^TestACPStdioHelper$"}
}

// Reading Codex's access takes about as long as the agent's own session
// start, so a chat start runs both at once.
func TestCodexACPReadsAccessWhileTheSessionStarts(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_CODEX", "1")
	t.Setenv("INITIAL_AGENT_MODE", "")
	// Unix socket paths are short; a test's own temporary directory may not be.
	dir, err := os.MkdirTemp("", "acp-codex")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "session")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("KENN_FORGE_ACP_SESSION_AWAITS", socket)
	previous := codexEffectiveAccess
	t.Cleanup(func() { codexEffectiveAccess = previous })
	// The probe releases the agent's pending session; a probe that waited
	// for the session would never run.
	codexEffectiveAccess = func(context.Context, []string, []string, string, map[string]any) (string, string, error) {
		conn, err := listener.Accept()
		if err != nil {
			return "", "", err
		}
		defer conn.Close()
		_, err = conn.Write([]byte{1})
		return "readOnly", "on-request", err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	manager := NewManager(Options{ACPPreferencesPath: filepath.Join(t.TempDir(), "preferences.json")})
	agent, err := manager.startACP(ctx, SessionInfo{TargetKey: "chat"}, codexACPFixtureCommand(t), t.TempDir(), nil, nil, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = agent.Stop(context.WithoutCancel(t.Context())) })
	assert.Equal(t, "read-only", publishedACPState(t, agent).ConfigOptions[0].CurrentValue)
}

func TestCodexACPRestoresMode(t *testing.T) {
	t.Setenv("KENN_FORGE_LOCALRUNTIME_HELPER", "1")
	t.Setenv("KENN_FORGE_ACP_FIXTURE", "1")
	t.Setenv("KENN_FORGE_ACP_CODEX", "1")
	t.Setenv("INITIAL_AGENT_MODE", "")
	previous := codexEffectiveAccess
	t.Cleanup(func() { codexEffectiveAccess = previous })
	command := codexACPFixtureCommand(t)
	for _, tc := range []struct {
		name, savedMode, mode, notice string
		probe, reject, reload, fatal  bool
		env                           map[string]string
	}{
		{name: "saved offered mode wins", savedMode: "read-only", mode: "read-only"},
		{name: "unoffered saved mode derives", savedMode: "removed", mode: "agent-full-access", probe: true},
		{name: "native reload derives", mode: "agent-full-access", probe: true, reload: true},
		{name: "derived setting failure keeps chat", mode: "agent", probe: true, reject: true, notice: "mode rejected"},
		{name: "saved setting failure is fatal", savedMode: "read-only", reject: true, fatal: true},
		// The agent's configured INITIAL_AGENT_MODE chooses the mode, so Forge
		// starts no Codex process to derive one.
		{name: "configured initial mode skips the probe", mode: "agent", env: map[string]string{"INITIAL_AGENT_MODE": "agent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			t.Setenv("KENN_FORGE_ACP_REJECT_MODE", "")
			if tc.reject {
				t.Setenv("KENN_FORGE_ACP_REJECT_MODE", "1")
			}
			calls := 0
			worktree := t.TempDir()
			codexEffectiveAccess = func(_ context.Context, probeCommand, env []string, cwd string, _ map[string]any) (string, string, error) {
				calls++
				if tc.name == "native reload derives" {
					require.NotEmpty(t, probeCommand)
					assert.Equal(command[0], probeCommand[0])
					assert.Equal(worktree, cwd)
					assert.Subset(env, []string{"KENN_FORGE_LOCALRUNTIME_HELPER=1", "KENN_FORGE_ACP_FIXTURE=1", "KENN_FORGE_ACP_CODEX=1", "INITIAL_AGENT_MODE="})
				}
				return "dangerFullAccess", "never", nil
			}
			manager := NewManager(Options{ACPPreferencesPath: filepath.Join(t.TempDir(), "preferences.json")})
			if tc.savedMode != "" {
				_, err := manager.acpConfigValues("chat", map[string]string{"mode": tc.savedMode})
				require.NoError(t, err)
			}
			var saved *acpSavedSession
			if tc.reload {
				saved = &acpSavedSession{SessionID: "fixture-session", LoadSession: true}
			}
			agent, err := manager.startACP(t.Context(), SessionInfo{TargetKey: "chat"}, command, worktree, nil, tc.env, saved, nil)
			if tc.probe {
				assert.Equal(1, calls)
			} else {
				assert.Zero(calls)
			}
			if tc.fatal {
				require.ErrorContains(t, err, "restore ACP setting mode")
				return
			}
			require.NoError(t, err)
			t.Cleanup(func() { _ = agent.Stop(context.WithoutCancel(t.Context())) })
			state := publishedACPState(t, agent)
			assert.Equal(tc.mode, state.ConfigOptions[0].CurrentValue)
			if tc.notice != "" {
				require.Len(t, state.Notices, 1)
				assert.Contains(state.Notices[0], tc.notice)
			} else {
				assert.Empty(state.Notices)
			}
			values, err := manager.acpConfigValues("chat", nil)
			require.NoError(t, err)
			assert.Equal(tc.savedMode, values["mode"])
		})
	}
}

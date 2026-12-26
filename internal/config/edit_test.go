package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveEditsExistingConfig(t *testing.T) {
	const disabled = `# Token lives in the work keychain; rotate every 90 days
sync_interval = "10m"   # slower on purpose, shared API quota
# Paused until the audit ends, do not delete:
# [[repos]]
# owner = "acme"
# name = "payments"
`
	const first = "[[repos]]\nowner='acme'\nname='a'\nextra=1\n"
	const last = "[[repos]] # B\nowner='acme'\nname='b'\nextra=2\n"
	const action = "[[quick_actions]]\nlabel='Triage'\nagent='opencode'\nprompt='triage'\n"
	const options = action + "[quick_actions.acp_options]\n"
	const model = options + "' model '='deep'\n"
	const work = `[[repo_presets]]
name = "work"

`
	const repos = `[[repos]]  # keep B
owner = "acme"
name = "b"
future = 1

[[repos]]
owner = "acme"
name = "c"
`
	const a = "[[agents]]\nkey='a'\ncommand=['a']\nextra=1\n"
	const b = "# B\n[[agents]]\nkey='b'\ncommand=['b']\nextra=2\n"
	const middle = "[terminal]\nfont_size=12\n"
	const env = "[agents.env]\nMODE='old'\n"
	const second = "[[quick_actions]]\nlabel='Review'\nagent='opencode'\nprompt='review'\n"
	const deep = "[quick_actions.acp_options]\nmodel='deep'\n"
	const otherEnv = "# B environment\n[agents.env]\nMODE='other'\n"
	add := func(c *Config) { c.Repos = append(c.Repos, Repo{Owner: "acme", Name: "d"}) }
	font := func(c *Config) { c.Terminal.FontSize = 14 }
	for _, tc := range []struct {
		name, input string
		change      func(*Config)
		want        string
	}{
		{"comments and disabled entries", disabled, font, disabled + "[terminal]\nfont_size = 14\n"},
		{"setting spelling and CRLF", "\ufeffAIRPLANE_MODE=true\r\nSync_Interval='10m'\r\n[Terminal]\r\nFont_Size=12\r\n[[Repos]]\r\nOwner='acme'\r\nName='a'\r\n[[agents]]\r\nkey='x'\r\ncommand=['x']\r\nenv={MODE='a',mode='b'}\r\n", func(c *Config) {
			c.AirplaneMode = false
			c.SyncInterval = "11m"
			c.Terminal.FontSize = 16
			c.Repos[0].TokenEnv = "WORK"
			c.Agents[0].Env["mode"] = "c"
		}, "\ufeffSync_Interval='11m'\r\n[Terminal]\r\nFont_Size=16\r\n[[Repos]]\r\nOwner='acme'\r\nName='a'\r\ntoken_env = 'WORK'\r\n[[agents]]\r\nkey='x'\r\ncommand=['x']\r\nenv={MODE = 'a', mode = 'c'}\r\n"},
		{"edit remaining repo", first + middle + last, func(c *Config) {
			c.Repos = c.Repos[1:]
			c.Repos[0].TokenEnv = "WORK_TOKEN"
		}, middle + last + "token_env = 'WORK_TOKEN'\n"},
		{"replace repo path", "[[repos]]\nrepo_path='acme/one'\nfuture=42\n", func(c *Config) {
			c.Repos[0] = Repo{RepoPath: "acme/two"}
		}, "[[repos]]\nname = 'two'\nowner = 'acme'\nplatform_repo_id = 0\nrepo_path = 'acme/two'\n"},
		{"remove ACP option", model, func(c *Config) { delete(c.QuickActions[0].ACPOptions, "model") }, action},
		{"edit ACP option", model, func(c *Config) { c.QuickActions[0].ACPOptions["model"] = "fast" }, options + "' model '='fast'\n"},
		{"reorder interleaved", action + a + deep + env + b + second + otherEnv, func(c *Config) {
			c.Agents[0], c.Agents[1] = c.Agents[1], c.Agents[0]
		}, action + b + otherEnv + deep + a + env + second},
		{"edit separated", a + middle + env + b, func(c *Config) { c.Agents[0].Env["MODE"] = "new" }, a + middle + "[agents.env]\nMODE='new'\n" + b},
		{"remove separated", a + middle + env + b, func(c *Config) { c.Agents = c.Agents[1:] }, middle + b},
		{"header", "# config\n[terminal]\nfont_size=12\n", func(c *Config) { c.AirplaneMode = true }, "# config\nairplane_mode = true\n[terminal]\nfont_size=12\n"},
		{"edit survivor", a + b, func(c *Config) {
			c.Agents = c.Agents[1:]
			c.Agents[0].Command = []string{"new"}
		}, "# B\n[[agents]]\nkey='b'\ncommand=['new']\nextra=2\n"},
		{"new identity", a + b, func(c *Config) {
			c.Agents = []Agent{c.Agents[1], {Key: "c", Command: []string{"c"}}}
		}, b + "[[agents]]\ncommand = ['c']\nkey = 'c'\nlabel = 'c'\n"},
		{"split sections", "[terminal]\nfuture=1\n[Terminal]\nfont_size=12\n", font, "[terminal]\nfuture=1\n[Terminal]\nfont_size=14\n"},
		{"two spellings", "[terminal]\nFont_Size=12\nfont_size=13\n", font, "[terminal]\nFont_Size=14\nfont_size=14\n"},
		{"multiline inline", "shell = {\n # mine\n command=['bash'],\n}\n", func(c *Config) { c.Shell.Command = []string{"zsh"} }, "# mine\nshell = {command = ['zsh']}\n"},
		{"inline edit", "repos=[{owner='a',name='b',future=1,token_env='OLD'}]\n", func(c *Config) { c.Repos[0].TokenEnv = "NEW" }, "repos=[{name = 'b', owner = 'a', platform_repo_id = 0, token_env = 'NEW'}]\n"},
		{"remove first", `# disabled
# [[repos]]
[[repos]] # paused
owner = "acme"
name = "a" # temporary

` + repos, func(c *Config) { c.Repos = c.Repos[1:] }, `# disabled
# [[repos]]
# paused
# temporary

` + repos},
		{"append", repos, add, repos + `[[repos]]
name = 'd'
owner = 'acme'
platform_repo_id = 0
`},
		{"append after disabled setting", first + "# token_env='WORK'\n\n# [[repos]]\n# name='z'\n\n" + middle, add, first + "# token_env='WORK'\n\n# [[repos]]\n# name='z'\n[[repos]]\nname = 'd'\nowner = 'acme'\nplatform_repo_id = 0\n\n" + middle},
		{"add env after disabled setting", a + "# label='A'\n\n" + b, func(c *Config) { c.Agents[0].Env = map[string]string{"MODE": "new"} }, a + "# label='A'\n[agents.env]\nMODE = 'new'\n\n" + b},
		{"remove before disabled setting", b + a + "# label='A'\n", func(c *Config) { c.Agents = c.Agents[:1] }, b + "# label='A'\n"},
		{"reorder with disabled setting", b + a + "# label='A'\n", func(c *Config) { c.Agents[0], c.Agents[1] = c.Agents[1], c.Agents[0] }, a + "# label='A'\n" + b},
		{"preset members", work + "[[repo_presets.repos]] # old route\nprovider='github'\nplatform_host='github.com'\nplatform_repo_id=42\nrepo_path='acme/old'\n", func(c *Config) { c.RepoPresets[0].Repos[0].RepoPath = "acme/new" }, work + "# old route\n[[repo_presets.repos]]\nplatform_host = 'github.com'\nplatform_repo_id = 42\nprovider = 'github'\nrepo_path = 'acme/new'\n"},
		{"dotted", "terminal.future=1\n", font, "terminal.future=1\nterminal.font_size = 14\n"},
		{"reset", "airplane_mode = true # travel\n", func(c *Config) { c.AirplaneMode = false }, "# travel\n"},
		{"remove table", "[shell] # personal\ncommand = ['bash'] # login\n", func(c *Config) { c.Shell = Shell{} }, "# personal\n# login\n"},
		{"array", "[shell]\ncommand = [\n# preferred\n'bash',\n]\n", func(c *Config) { c.Shell.Command = []string{"zsh"} }, "[shell]\n# preferred\ncommand = ['zsh']\n"},
		{"unchanged", "\ufeff# mine\nport = 8_091\nfuture = 'x'\n", func(*Config) {}, "\ufeff# mine\nport = 8_091\nfuture = 'x'\n"},
		{"inline list", `repos = [{owner="acme",name="b",future=1}]
`, add, `repos = [{name = 'b', owner = 'acme', platform_repo_id = 0}, {name = 'd', owner = 'acme', platform_repo_id = 0}]
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, tc.input)
			cfg, err := Load(path)
			require.NoError(t, err)
			tc.change(cfg)
			require.NoError(t, cfg.Save(path))
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(data))
			saved, err := Load(path)
			require.NoError(t, err)
			require.NoError(t, cfg.Validate())
			want, err := cfg.fileForm(path)
			require.NoError(t, err)
			got, err := saved.fileForm(path)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestSaveRefusesToUndoEditsItNeverLoaded(t *testing.T) {
	require := require.New(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	write := func(body string) { require.NoError(os.WriteFile(path, []byte(body), 0o600)) }
	write("sync_interval = \"5m\"\n")
	cfg, err := Load(path)
	require.NoError(err)
	cfg.AirplaneMode = true
	require.NoError(cfg.Save(path))
	cfg.AirplaneMode = false
	require.NoError(cfg.Save(path), "a save counts as loaded")

	const edited = "sync_interval = \"10m\"\n"
	write(edited)
	copied := *cfg
	cfg.AirplaneMode = true
	_, unloaded := errors.AsType[*UnloadedEditsError](cfg.Save(path))
	require.True(unloaded, "the edit was not loaded")
	candidate, err := Load(path)
	require.NoError(err)
	cfg.RejectEdits(candidate, "no token")
	require.ErrorContains(copied.Save(path), "no token")
	body, err := os.ReadFile(path)
	require.NoError(err)
	require.Equal(edited, string(body))

	other := filepath.Join(t.TempDir(), "other.toml")
	require.NoError(os.WriteFile(other, []byte(edited), 0o600))
	require.NoError(cfg.Save(other), "only the file it was loaded from is protected")
	cfg, err = Load(path)
	require.NoError(err)
	cfg.AirplaneMode = true
	require.NoError(cfg.Save(path))
}

func TestSaveRefusesToRefillAnEmptiedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("sync_interval = \"10m\"\n"), 0o600))
	cfg, err := Load(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	_, unloaded := errors.AsType[*UnloadedEditsError](cfg.Save(path))
	require.True(t, unloaded)
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Empty(t, body)

	require.NoError(t, os.Remove(path))
	require.NoError(t, cfg.Save(path), "a missing file has no edits to undo")
}

func TestSaveReportsMalformedEditsWhenTheEnvironmentOverridesThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("port = 8091\n"), 0o600))
	t.Setenv("KENN_FORGE_PORT", "8094")
	cfg, err := Load(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("port = \"bad\"\n"), 0o600))

	unloaded, ok := errors.AsType[*UnloadedEditsError](cfg.Save(path))
	require.True(t, ok)
	require.Contains(t, unloaded.Reason, "port")
}

func TestSaveStockNomicToGraniteServer(t *testing.T) {
	if !graniteServed() {
		t.Skip("Granite unavailable")
	}
	path := writeConfig(t, `local_embeddings = "builtin"
[embeddings]
model = "nomic-embed-text" # model
dims = 768
document_prefix = "search_document: "
query_prefix = "search_query: "
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	cfg.LocalEmbeddings = ""
	cfg.Embeddings = DefaultLocalEmbeddingRecipe()
	cfg.Embeddings.BaseURL = "https://example.com/v1"
	require.NoError(t, cfg.Save(path))
	saved, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, cfg.Embeddings, saved.Embeddings)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "# model")
}

func TestSaveAgentOrder(t *testing.T) {
	const a = "# A\n[[agents]]\nkey='a'\ncommand=['a']\nextra=1\n"
	const b = "# B\n[[agents]]\nkey='b'\ncommand=['b']\nextra=2\n"
	path := writeConfig(t, a+b)
	cfg, err := Load(path)
	require.NoError(t, err)
	cfg.Agents = []Agent{cfg.Agents[1], {Key: "c", Command: []string{"c"}}, cfg.Agents[0]}
	require.NoError(t, cfg.Save(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, b+"[[agents]]\ncommand = ['c']\nkey = 'c'\nlabel = 'c'\n"+a, string(data))
}

func TestSaveQuickActionsAfterMultilinePrompt(t *testing.T) {
	const a = "[[quick_actions]]\nlabel='A'\nagent='opencode'\nprompt='''\n# Steps\n# done'''\n"
	const b = "# B\n[[quick_actions]]\nlabel='B'\nagent='opencode'\nprompt='b'\n"
	path := writeConfig(t, a+b)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.Len(t, cfg.QuickActions, 2)
	cfg.QuickActions[1].Prompt = "new"
	require.NoError(t, cfg.Save(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, a+strings.Replace(b, "'b'", "'new'", 1), string(data))

	cfg.QuickActions[0], cfg.QuickActions[1] = cfg.QuickActions[1], cfg.QuickActions[0]
	require.NoError(t, cfg.Save(path))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(b, "'b'", "'new'", 1)+a, string(data))
}

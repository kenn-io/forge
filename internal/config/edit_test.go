package config

import (
	"os"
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
	const github = "[[repo_presets.repos]] # github\nprovider='github'\n"
	const gitlab = "[[repo_presets.repos]] # gitlab\nprovider='gitlab'\n"
	const identity = "platform_host='git.example.com'\nplatform_repo_id=42\nrepo_path='acme/app'\n"
	const moved = "platform_host='git.example.com'\nplatform_repo_id=42\nrepo_path='acme/new'\n"
	const preset = work + `[[repo_presets.repos]]
provider = "github"
platform_host = "github.com"
platform_repo_id = 42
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
			c.Repos[0].Name = "b"
			c.Agents[0].Env["mode"] = "c"
		}, "\ufeffSync_Interval='11m'\r\n[Terminal]\r\nFont_Size=16\r\n[[Repos]]\r\nOwner='acme'\r\nName='b'\r\n[[agents]]\r\nkey='x'\r\ncommand=['x']\r\nenv={MODE = 'a', mode = 'c'}\r\n"},
		{"edit remaining repo", first + middle + last, func(c *Config) {
			c.Repos = c.Repos[1:]
			c.Repos[0].TokenEnv = "WORK_TOKEN"
		}, middle + last + "token_env = 'WORK_TOKEN'\n"},
		{"rename pinned repo", "[[repos]]\nowner='acme'\nname='a'\nplatform_repo_id=1\n[[repos]] # B\nowner='acme'\nname='b'\nplatform_repo_id=2\nfuture=42\n", func(c *Config) {
			c.Repos = c.Repos[1:]
			c.Repos[0].Name = "renamed"
		}, "[[repos]] # B\nowner='acme'\nname='renamed'\nplatform_repo_id=2\nfuture=42\n"},
		{"replace repo path", "[[repos]]\nrepo_path='acme/one'\nfuture=42\n", func(c *Config) {
			c.Repos[0] = Repo{RepoPath: "acme/two"}
		}, "[[repos]]\nname = 'two'\nowner = 'acme'\nplatform_repo_id = 0\nrepo_path = 'acme/two'\n"},
		{"remove ACP option", model, func(c *Config) { delete(c.QuickActions[0].ACPOptions, "model") }, action},
		{"edit ACP option", model, func(c *Config) { c.QuickActions[0].ACPOptions["model"] = "fast" }, options + "' model '='fast'\n"},
		{"preset providers", work + github + identity + gitlab + identity, func(c *Config) {
			repos := c.RepoPresets[0].Repos
			repos[0], repos[1] = repos[1], repos[0]
			repos[0].RepoPath, repos[1].RepoPath = "acme/new", "acme/new"
		}, work + gitlab + moved + github + moved},
		{"swap separated", a + middle + env + b, func(c *Config) { c.Agents[0], c.Agents[1] = c.Agents[1], c.Agents[0] }, b + middle + a + env},
		{"edit separated", a + middle + env + b, func(c *Config) { c.Agents[0].Env["MODE"] = "new" }, a + middle + "[agents.env]\nMODE='new'\n" + b},
		{"remove separated", a + middle + env + b, func(c *Config) { c.Agents = c.Agents[1:] }, middle + b},
		{"date", "terminal={future=2020-01-01}\n", font, "terminal={font_size = 14, future = 2020-01-01}\n"},
		{"header", "# config\n[terminal]\nfont_size=12\n", func(c *Config) { c.AirplaneMode = true }, "# config\nairplane_mode = true\n[terminal]\nfont_size=12\n"},
		{"rename", "[[repos]] # mine\nowner='a'\nname='b'\nfuture=1\n", func(c *Config) { c.Repos[0].Name = "c" }, "[[repos]] # mine\nowner='a'\nname='c'\nfuture=1\n"},
		{"edit survivor", a + b, func(c *Config) {
			c.Agents = c.Agents[1:]
			c.Agents[0].Command = []string{"new"}
		}, "# B\n[[agents]]\nkey='b'\ncommand=['new']\nextra=2\n"},
		{"new identity", a + b, func(c *Config) {
			c.Agents = []Agent{c.Agents[1], {Key: "c", Command: []string{"c"}}}
		}, b + "[[agents]]\ncommand = ['c']\nkey = 'c'\nlabel = 'c'\n"},
		{"swap", "# A\n" + a + b, func(c *Config) {
			c.Agents[0], c.Agents[1] = c.Agents[1], c.Agents[0]
		}, b + "# A\n" + a},
		{"split sections", "[terminal]\nfuture=1\n[Terminal]\nfont_size=12\n", font, "[terminal]\nfuture=1\n[Terminal]\nfont_size=14\n"},
		{"two spellings", "[terminal]\nFont_Size=12\nfont_size=13\n", font, "[terminal]\nFont_Size=14\nfont_size=14\n"},
		{"multiline inline", "terminal = {\n # mine\n font_size=12,\n}\n", font, "# mine\nterminal = {font_size = 14}\n"},
		{"inline edit", "repos=[{owner='a',name='b',future=1,token_env='OLD'}]\n", func(c *Config) { c.Repos[0].TokenEnv = "NEW" }, "repos=[{future = 1, name = 'b', owner = 'a', token_env = 'NEW'}]\n"},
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
		{"preset", preset + `repo_path = "acme/old" # moved
`, func(c *Config) { c.RepoPresets[0].Repos[0].RepoPath = "acme/new" }, preset + `repo_path = 'acme/new' # moved
`},
		{"dotted", "terminal.future=1\n", font, "terminal.future=1\nterminal.font_size = 14\n"},
		{"reset", "airplane_mode = true # travel\n", func(c *Config) { c.AirplaneMode = false }, "# travel\n"},
		{"inline unknown", "shell={command=['bash'], future=1}\n", func(c *Config) { c.Shell = Shell{} }, "shell={future = 1}\n"},
		{"remove table", "[shell] # personal\ncommand = ['bash'] # login\n", func(c *Config) { c.Shell = Shell{} }, "# personal\n# login\n"},
		{"array", "[shell]\ncommand = [\n# preferred\n'bash',\n]\n", func(c *Config) { c.Shell.Command = []string{"zsh"} }, "[shell]\n# preferred\ncommand = ['zsh']\n"},
		{"unchanged", "\ufeff# mine\nport = 8_091\nfuture = 'x'\n", func(*Config) {}, "\ufeff# mine\nport = 8_091\nfuture = 'x'\n"},
		{"inline list", `repos = [{owner="acme",name="b",future=1}]
`, add, `repos = [{future = 1, name = 'b', owner = 'acme'}, {name = 'd', owner = 'acme', platform_repo_id = 0}]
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

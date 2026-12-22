package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveKeepsCommentsAndDisabledEntries(t *testing.T) {
	const input = `# Token lives in the work keychain; rotate every 90 days
sync_interval = "10m"   # slower on purpose, shared API quota
# Paused until the audit ends, do not delete:
# [[repos]]
# owner = "acme"
# name = "payments"
`
	path := writeConfig(t, input)
	cfg, err := Load(path)
	require.NoError(t, err)
	cfg.Terminal.FontSize = 14
	require.NoError(t, cfg.Save(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, input+"[terminal]\nfont_size = 14\n", string(data))
	saved, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, 14, saved.Terminal.FontSize)
}

func TestSaveEditsExistingConfig(t *testing.T) {
	const preset = `[[repo_presets]]
name = "work"

[[repo_presets.repos]]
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
	add := func(c *Config) { c.Repos = append(c.Repos, Repo{Owner: "acme", Name: "d"}) }
	font := func(c *Config) { c.Terminal.FontSize = 14 }
	for _, tc := range []struct {
		name, input string
		change      func(*Config)
		want        string
	}{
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
		{"multiline inline", "terminal = {\n # mine\n font_size=12,\n}\n", font, "terminal = {\n # mine\n font_size=14,\n}\n"},
		{"BOM and CRLF", "\ufeff[terminal]\r\nfont_size=12\r\n", font, "\ufeff[terminal]\r\nfont_size=14\r\n"},
		{"inline edit", "repos=[{owner='a',name='b',future=1,token_env='OLD'}]\n", func(c *Config) { c.Repos[0].TokenEnv = "NEW" }, "repos=[{owner='a',name='b',future=1,token_env='NEW'}]\n"},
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
		{"inline table", "terminal = {font_size=13, future=1}\n", font, "terminal = {font_size=14, future=1}\n"},
		{"add inline", "terminal = {future=1}\n", font, "terminal = {font_size = 14, future = 1}\n"},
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

func TestSavePreservesSettingSpelling(t *testing.T) {
	path := writeConfig(t, "AIRPLANE_MODE=true\r\nSync_Interval='10m'\r\n[Terminal]\r\nFont_Size=12\r\n[[Repos]]\r\nOwner='acme'\r\nName='a'\r\n[[agents]]\r\nkey='x'\r\ncommand=['x']\r\nenv={MODE='a',mode='b'}\r\n")
	cfg, err := Load(path)
	require.NoError(t, err)
	cfg.AirplaneMode = false
	cfg.SyncInterval = "11m"
	cfg.Terminal.FontSize = 16
	cfg.Repos[0].Name = "b"
	cfg.Agents[0].Env["mode"] = "c"
	require.NoError(t, cfg.Save(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "Sync_Interval='11m'\r\n[Terminal]\r\nFont_Size=16\r\n[[Repos]]\r\nname = 'b'\r\nowner = 'acme'\r\nplatform_repo_id = 0\r\n[[agents]]\r\nkey='x'\r\ncommand=['x']\r\nenv={MODE='a',mode='c'}\r\n", string(data))
}

func TestSaveKeepsRepoIdentityAndPosition(t *testing.T) {
	const first = "[[repos]]\nowner='acme'\nname='a'\nextra=1\n"
	const middle = "[terminal]\nfont_size=14\n"
	const last = "[[repos]] # B\nowner='acme'\nname='b'\nextra=2\n"
	for _, drop := range []bool{false, true} {
		path := writeConfig(t, first+middle+last)
		cfg, err := Load(path)
		require.NoError(t, err)
		cfg.Repos[1].TokenEnv = "WORK_TOKEN"
		if drop {
			cfg.Repos = cfg.Repos[1:]
		}
		require.NoError(t, cfg.Save(path))
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(data), middle+last+"token_env = 'WORK_TOKEN'\n")
		if drop {
			assert.NotContains(t, string(data), "extra=1")
		}
	}
}

func TestSaveKeepsRenamedPinnedRepo(t *testing.T) {
	path := writeConfig(t, "[[repos]]\nowner='acme'\nname='a'\nplatform_repo_id=1\n[[repos]] # B\nowner='acme'\nname='b'\nplatform_repo_id=2\nfuture=42\n")
	cfg, err := Load(path)
	require.NoError(t, err)
	cfg.Repos = cfg.Repos[1:]
	cfg.Repos[0].Name = "renamed"
	require.NoError(t, cfg.Save(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "future=42")
}

func TestLoadOrCreateUpgradesRelaySpellings(t *testing.T) {
	t.Setenv("KENN_FORGE_HOME", t.TempDir())
	const terminal = "terminal = {\n font_size=12,\n}\n"
	for _, input := range []string{"relay.url='https://relay.example.com'", "relay={url='https://relay.example.com'}", "[relay]\nurl='https://relay.example.com'"} {
		path := writeConfig(t, terminal+input+" # private\n")
		_, err := LoadOrCreate(path)
		require.NoError(t, err)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(data), terminal)
		assert.Contains(t, string(data), "# private")
		saved, err := Load(path)
		require.NoError(t, err)
		assert.False(t, saved.upgradedRelay)
		require.Len(t, saved.Relays, 1)
		assert.Equal(t, "https://relay.example.com", saved.Relays[0].URL)
	}
}

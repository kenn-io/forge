package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"go.kenn.io/forge/internal/cli/serve"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/devbox"
	"go.kenn.io/forge/internal/procutil"
)

func newDevboxCommand(run serve.Runner) *cobra.Command {
	root := &cobra.Command{Use: "devbox", Short: "Execution workers and account-scoped GitHub access"}
	var workerConfig string
	worker := &cobra.Command{
		Use: "worker", Short: "Run an execution-only workspace worker", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(workerConfig)
			if err != nil {
				return err
			}
			if !cfg.ExecutionWorker.Enabled {
				return errors.New("worker command requires execution_worker.enabled=true")
			}
			return run(serve.Options{ConfigPath: workerConfig, DisableSync: true})
		},
	}
	worker.Flags().StringVar(&workerConfig, "config", "", "worker TOML configuration")
	_ = worker.MarkFlagRequired("config")
	var brokerConfig string
	broker := &cobra.Command{
		Use: "broker", Short: "Serve UID-bound GitHub App credentials on a Unix socket", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var cfg devbox.BrokerConfig
			metadata, err := toml.DecodeFile(brokerConfig, &cfg)
			if err != nil {
				return err
			}
			if len(metadata.Undecoded()) != 0 {
				return fmt.Errorf("unknown broker settings: %v", metadata.Undecoded())
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer cancel()
			return devbox.ServeBroker(ctx, cfg)
		},
	}
	broker.Flags().StringVar(&brokerConfig, "config", "", "broker TOML configuration")
	_ = broker.MarkFlagRequired("config")
	var credentialSocket string
	credential := &cobra.Command{
		Use: "credential get|store|erase", Short: "Git credential helper for an execution account", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client := devbox.NewBrokerClient(credentialSocket)
			defer client.Close()
			return devbox.RunCredential(cmd.Context(), client, args[0], cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	credential.Flags().StringVar(&credentialSocket, "socket", "", "account credential broker socket")
	_ = credential.MarkFlagRequired("socket")
	var githubSocket, repository string
	github := &cobra.Command{
		Use: "github --repository owner/name -- pr <command>", Short: "Run a supported GitHub PR command with App credentials", Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDevboxGitHub(cmd.Context(), cmd, githubSocket, repository, args)
		},
	}
	github.Flags().StringVar(&githubSocket, "socket", "", "account credential broker socket")
	github.Flags().StringVar(&repository, "repository", "", "admitted GitHub owner/name")
	_ = github.MarkFlagRequired("socket")
	_ = github.MarkFlagRequired("repository")
	var registryConfig string
	registry := &cobra.Command{
		Use: "registry", Short: "Serve devbox discovery through a trusted Unix-socket proxy", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var cfg devbox.RegistryConfig
			metadata, err := toml.DecodeFile(registryConfig, &cfg)
			if err != nil {
				return err
			}
			if len(metadata.Undecoded()) != 0 {
				return fmt.Errorf("unknown registry settings: %v", metadata.Undecoded())
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer cancel()
			return devbox.ServeRegistry(ctx, cfg)
		},
	}
	registry.Flags().StringVar(&registryConfig, "config", "", "registry TOML configuration")
	_ = registry.MarkFlagRequired("config")
	root.AddCommand(worker, broker, registry, credential, github)
	return root
}

func runDevboxGitHub(ctx context.Context, command *cobra.Command, socket, repository string, args []string) error {
	const supportedCommands = " create edit comment view list checks close reopen ready "
	const authorCommands = " close reopen ready "
	if args[0] != "pr" || !strings.Contains(supportedCommands, " "+args[1]+" ") {
		return errors.New("supported GitHub commands: pr create, edit, comment, view, list, checks, close, reopen, ready")
	}
	action := args[1]
	checkAuthor := strings.Contains(authorCommands, " "+action+" ")
	selector, repo, actionFlags := "", "", []string(nil)
	if checkAuthor {
		var help bool
		var err error
		selector, repo, actionFlags, help, err = devboxGitHubActionFlags(action, args[2:], false)
		if err != nil {
			return err
		}
		if help {
			return runDevboxGitHubHelp(ctx, command, args)
		}
	}
	repoOwner, repoName, err := devbox.ParseRepository(repository)
	if err != nil {
		return err
	}
	client := devbox.NewBrokerClient(socket)
	defer client.Close()
	credential, err := client.Credential(ctx, repository, "pr")
	if err != nil {
		return err
	}
	privateConfig, err := os.MkdirTemp("", "forge-devbox-gh-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(privateConfig)
	env := devboxGitHubEnv(credential.Token, privateConfig, repository)
	switch {
	case credential.Service:
		updatedArgs, help, err := devboxServiceGitHubArgs(ctx, command, env, credential.AppSlug, repoOwner, repoName, args, checkAuthor)
		if err != nil {
			return err
		}
		if help {
			return runDevboxGitHubHelp(ctx, command, args)
		}
		args = updatedArgs
	case checkAuthor:
		prURL, err := devboxAppPullRequest(ctx, command, env, credential.AppSlug, selector, repo)
		if err != nil {
			return err
		}
		args = append([]string{"pr", action, prURL}, actionFlags...)
	}
	child := procutil.CommandContext(ctx, "gh", args...)
	child.Stdin, child.Stdout, child.Stderr = command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr()
	child.Env = env
	return child.Run()
}

func runDevboxGitHubHelp(ctx context.Context, command *cobra.Command, args []string) error {
	child := procutil.CommandContext(ctx, "gh", args...)
	child.Stdin, child.Stdout, child.Stderr = command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr()
	return child.Run()
}

func devboxServiceGitHubArgs(
	ctx context.Context, command *cobra.Command, env []string,
	appSlug, repoOwner, repoName string, args []string, checkAuthor bool,
) ([]string, bool, error) {
	action := args[1]
	if action == "list" {
		return nil, false, errors.New("service accounts cannot list pull requests")
	}
	selector, repo, actionFlags, help, err := devboxGitHubActionFlags(action, args[2:], true)
	if err != nil {
		return nil, false, err
	}
	if help {
		return nil, true, nil
	}
	if repo != "" && !devboxMatchesRepository(repo, repoOwner, repoName) {
		return nil, false, errors.New("service accounts can only access the admitted repository")
	}
	if action == "create" {
		hasHead := false
		for _, flag := range actionFlags {
			if head, ok := strings.CutPrefix(flag, "--head="); ok {
				if strings.Contains(head, ":") {
					return nil, false, errors.New("service accounts cannot create cross-repository pull requests")
				}
				if head != "" {
					hasHead = true
				}
			}
		}
		if !hasHead {
			if err := devboxServiceValidateCreateRemote(ctx, repoOwner, repoName); err != nil {
				return nil, false, err
			}
		}
		return append([]string{"pr", "create"}, actionFlags...), false, nil
	}
	if selector != "" {
		if strings.Contains(selector, "://") {
			if !devboxMatchesPullRequestURL(selector, repoOwner, repoName, false) {
				return nil, false, errors.New("service accounts can only access pull requests in the admitted repository")
			}
		} else if strings.Contains(selector, ":") {
			return nil, false, errors.New("service accounts cannot access cross-repository pull requests")
		}
	}
	prURL, err := devboxServicePullRequest(ctx, command, env, appSlug, repoOwner, repoName, selector, checkAuthor)
	if err != nil {
		return nil, false, err
	}
	return append([]string{"pr", action, prURL}, actionFlags...), false, nil
}

func devboxGitHubEnv(token, config, repository string) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "GH_") && !strings.HasPrefix(name, "GITHUB_") {
			env = append(env, entry)
		}
	}
	return append(env, "GH_TOKEN="+token, "GH_CONFIG_DIR="+config,
		"GH_REPO=github.com/"+repository, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1")
}

// devboxAppPullRequest returns the URL of the selected pull request after
// checking that the GitHub App authored it.
func devboxAppPullRequest(ctx context.Context, command *cobra.Command, env []string, appSlug, selector, repo string) (string, error) {
	viewArgs := []string{"pr", "view", "--json", "author,url"}
	if repo != "" {
		viewArgs = append(viewArgs, "--repo", repo)
	}
	if selector != "" {
		viewArgs = append(viewArgs, "--", selector)
	}
	view := procutil.CommandContext(ctx, "gh", viewArgs...)
	view.Env = env
	view.Stderr = command.ErrOrStderr()
	output, err := view.Output()
	if err != nil {
		return "", fmt.Errorf("look up pull request author: %w", err)
	}
	var result struct {
		URL    string `json:"url"`
		Author struct {
			Login string `json:"login"`
			IsBot bool   `json:"is_bot"`
		} `json:"author"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("read pull request author: %w", err)
	}
	if !result.Author.IsBot || result.Author.Login != "app/"+appSlug {
		return "", fmt.Errorf("pull request author %q is not GitHub App %q", result.Author.Login, appSlug)
	}
	return result.URL, nil
}

// devboxServicePullRequest returns the canonical URL of the selected pull
// request after verifying that it belongs to the admitted repository, comes
// from a branch in that same repository (not a fork), and—when checkAuthor is
// set—was authored by the GitHub App.
func devboxServicePullRequest(
	ctx context.Context, command *cobra.Command, env []string,
	appSlug, repoOwner, repoName, selector string, checkAuthor bool,
) (string, error) {
	fields := "url,isCrossRepository,headRepository,headRepositoryOwner"
	if checkAuthor {
		fields = "author," + fields
	}
	viewArgs := []string{"pr", "view", "--json", fields}
	if selector != "" {
		viewArgs = append(viewArgs, "--", selector)
	}
	view := procutil.CommandContext(ctx, "gh", viewArgs...)
	view.Env = env
	view.Stderr = command.ErrOrStderr()
	output, err := view.Output()
	if err != nil {
		return "", fmt.Errorf("look up pull request: %w", err)
	}
	var result struct {
		URL               string `json:"url"`
		IsCrossRepository bool   `json:"isCrossRepository"`
		Author            struct {
			Login string `json:"login"`
			IsBot bool   `json:"is_bot"`
		} `json:"author"`
		HeadRepository *struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("read pull request metadata: %w", err)
	}
	if !devboxMatchesPullRequestURL(result.URL, repoOwner, repoName, true) {
		return "", errors.New("service accounts can only access pull requests in the admitted repository")
	}
	if result.IsCrossRepository || result.HeadRepository == nil || result.HeadRepositoryOwner == nil ||
		!strings.EqualFold(result.HeadRepositoryOwner.Login, repoOwner) ||
		!strings.EqualFold(result.HeadRepository.Name, repoName) {
		return "", errors.New("service accounts cannot access cross-repository pull requests")
	}
	if checkAuthor && (!result.Author.IsBot || result.Author.Login != "app/"+appSlug) {
		return "", fmt.Errorf("pull request author %q is not GitHub App %q", result.Author.Login, appSlug)
	}
	return result.URL, nil
}

func devboxMatchesRepository(raw, wantOwner, wantName string) bool {
	value := strings.TrimSpace(raw)
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Host, "github.com") ||
			parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return false
		}
		value = strings.TrimPrefix(parsed.Path, "/")
	} else if after, ok := strings.CutPrefix(strings.ToLower(value), "github.com/"); ok {
		value = value[len(value)-len(after):]
	}
	owner, name, err := devbox.ParseRepository(value)
	if err != nil {
		return false
	}
	return strings.EqualFold(owner, wantOwner) && strings.EqualFold(name, wantName)
}

func devboxMatchesGitRemote(raw, wantOwner, wantName string) bool {
	value := strings.TrimSpace(raw)
	if after, ok := strings.CutPrefix(strings.ToLower(value), "git@github.com:"); ok {
		value = value[len(value)-len(after):]
		return devboxMatchesRepository(value, wantOwner, wantName)
	}
	if strings.HasPrefix(strings.ToLower(value), "ssh://") {
		parsed, err := url.Parse(value)
		if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return false
		}
		return devboxMatchesRepository(strings.TrimPrefix(parsed.Path, "/"), wantOwner, wantName)
	}
	return devboxMatchesRepository(value, wantOwner, wantName)
}

// devboxServiceValidateCreateRemote ensures that when `pr create` omits
// --head, the current Git branch's push/tracking remote (and every fetch/push
// URL configured on it) belongs to the admitted repository. Leaving --head
// unset preserves gh's automatic push of a new unpushed same-repo branch.
func devboxServiceValidateCreateRemote(ctx context.Context, repoOwner, repoName string) error {
	branchOut, _ := procutil.CommandContext(ctx, "git", "symbolic-ref", "--short", "HEAD").Output()
	branch := strings.TrimSpace(string(branchOut))
	if branch == "" {
		return nil
	}
	remote := ""
	for _, key := range []string{"branch." + branch + ".pushRemote", "remote.pushDefault", "branch." + branch + ".remote"} {
		out, err := procutil.CommandContext(ctx, "git", "config", "--get", key).Output()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			remote = strings.TrimSpace(string(out))
			break
		}
	}
	if remote == "" {
		remote = "origin"
	}
	matched := false
	for _, key := range []string{"remote." + remote + ".url", "remote." + remote + ".pushurl"} {
		out, err := procutil.CommandContext(ctx, "git", "config", "--get-all", key).Output()
		if err != nil {
			continue
		}
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			remoteURL := strings.TrimSpace(line)
			if remoteURL == "" {
				continue
			}
			if !devboxMatchesGitRemote(remoteURL, repoOwner, repoName) {
				return errors.New("service accounts cannot create cross-repository pull requests")
			}
			matched = true
		}
	}
	if matched {
		return nil
	}
	// If the preferred remote has no URL, refuse if any other configured remote
	// points outside the admitted repository (gh could otherwise pick it).
	remotesOut, err := procutil.CommandContext(ctx, "git", "config", "--get-regexp", `^remote\.[^.]+\.(url|pushurl)$`).Output()
	if err != nil {
		return nil
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(remotesOut)), "\n") {
		_, remoteURL, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && remoteURL != "" && !devboxMatchesGitRemote(remoteURL, repoOwner, repoName) {
			return errors.New("service accounts cannot create cross-repository pull requests")
		}
	}
	return nil
}

func devboxMatchesPullRequestURL(raw, wantOwner, wantName string, strict bool) bool {
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Host, "github.com") || parsed.User != nil {
		return false
	}
	if strict && (parsed.RawQuery != "" || parsed.Fragment != "") {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if strict && len(segments) != 4 {
		return false
	}
	if len(segments) < 4 || !strings.EqualFold(segments[0], wantOwner) || !strings.EqualFold(segments[1], wantName) || segments[2] != "pull" {
		return false
	}
	number, err := strconv.Atoi(segments[3])
	return err == nil && number > 0 && strconv.Itoa(number) == segments[3]
}

func devboxGitHubActionFlags(action string, rawArgs []string, omitRepo bool) (string, string, []string, bool, error) {
	flags := pflag.NewFlagSet("gh pr "+action, pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolP("help", "h", false, "")
	flags.StringP("repo", "R", "", "")
	switch action {
	case "close", "reopen":
		flags.StringP("comment", "c", "", "")
	case "create":
		flags.StringArrayP("assignee", "a", nil, "")
		flags.StringArray("attach", nil, "")
		flags.StringP("base", "B", "", "")
		flags.StringP("body", "b", "", "")
		flags.StringP("body-file", "F", "", "")
		flags.BoolP("draft", "d", false, "")
		flags.Bool("dry-run", false, "")
		flags.BoolP("editor", "e", false, "")
		flags.BoolP("fill", "f", false, "")
		flags.Bool("fill-first", false, "")
		flags.Bool("fill-verbose", false, "")
		flags.StringP("head", "H", "", "")
		flags.StringArrayP("label", "l", nil, "")
		flags.StringP("milestone", "m", "", "")
		flags.Bool("no-maintainer-edit", false, "")
		flags.StringArrayP("project", "p", nil, "")
		flags.String("recover", "", "")
		flags.StringArrayP("reviewer", "r", nil, "")
		flags.StringP("template", "T", "", "")
		flags.StringP("title", "t", "", "")
		flags.BoolP("web", "w", false, "")
	case "view":
		flags.BoolP("comments", "c", false, "")
		flags.StringP("jq", "q", "", "")
		flags.StringArray("json", nil, "")
		flags.StringP("template", "t", "", "")
		flags.BoolP("web", "w", false, "")
	case "checks":
		flags.Bool("fail-fast", false, "")
		flags.IntP("interval", "i", 10, "")
		flags.StringP("jq", "q", "", "")
		flags.StringArray("json", nil, "")
		flags.Bool("required", false, "")
		flags.StringP("template", "t", "", "")
		flags.Bool("watch", false, "")
		flags.BoolP("web", "w", false, "")
	case "edit":
		flags.StringArray("add-assignee", nil, "")
		flags.StringArray("add-label", nil, "")
		flags.StringArray("add-project", nil, "")
		flags.StringArray("add-reviewer", nil, "")
		flags.StringArray("attach", nil, "")
		flags.StringP("base", "B", "", "")
		flags.StringP("body", "b", "", "")
		flags.StringP("body-file", "F", "", "")
		flags.StringP("milestone", "m", "", "")
		flags.StringArray("remove-assignee", nil, "")
		flags.StringArray("remove-label", nil, "")
		flags.Bool("remove-milestone", false, "")
		flags.StringArray("remove-project", nil, "")
		flags.StringArray("remove-reviewer", nil, "")
		flags.StringP("title", "t", "", "")
	case "comment":
		flags.StringArray("attach", nil, "")
		flags.StringP("body", "b", "", "")
		flags.StringP("body-file", "F", "", "")
		flags.Bool("create-if-none", false, "")
		flags.Bool("delete-last", false, "")
		flags.Bool("edit-last", false, "")
		flags.BoolP("editor", "e", false, "")
		flags.BoolP("web", "w", false, "")
		flags.Bool("yes", false, "")
	}
	if err := flags.Parse(rawArgs); err != nil {
		return "", "", nil, false, err
	}
	help, _ := flags.GetBool("help")
	if help {
		return "", "", nil, true, nil
	}
	maxArgs := 1
	if action == "create" {
		maxArgs = 0
	}
	if flags.NArg() > maxArgs {
		return "", "", nil, false, fmt.Errorf("gh pr %s accepts at most %d positional argument(s)", action, maxArgs)
	}
	repo, _ := flags.GetString("repo")
	var actionFlags []string
	flags.Visit(func(flag *pflag.Flag) {
		if flag.Name == "help" || (omitRepo && flag.Name == "repo") {
			return
		}
		if flag.Value.Type() == "stringArray" {
			values, _ := flags.GetStringArray(flag.Name)
			for _, value := range values {
				actionFlags = append(actionFlags, "--"+flag.Name+"="+value)
			}
			return
		}
		actionFlags = append(actionFlags, "--"+flag.Name+"="+flag.Value.String())
	})
	return flags.Arg(0), repo, actionFlags, false, nil
}

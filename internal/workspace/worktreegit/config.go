package worktreegit

import (
	"context"
	"strings"
)

// ConfigValue returns one Git setting. An unset key is an error.
func ConfigValue(
	ctx context.Context,
	dir, key string,
) (string, error) {
	out, err := UncappedOutput(ctx, dir, "config", "--get", key)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// RemoteURL returns the URL of a remote in dir.
func RemoteURL(
	ctx context.Context,
	dir, remote string,
) (string, error) {
	out, err := UncappedOutput(ctx, dir, "remote", "get-url", remote)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

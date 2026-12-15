package githubapp

import (
	"context"
	"time"

	"go.kenn.io/forge/githubapp"
	"go.kenn.io/forge/internal/tracing"
	"go.kenn.io/kit/secretref"
)

// MintInstallationToken signs an app JWT with the private key and
// exchanges it for an installation access token on host. This is the
// bridge the tokenauth github_app source kind calls; the returned
// expiry drives the source's refresh cache.
func MintInstallationToken(
	ctx context.Context,
	host string,
	appID int64,
	privateKey secretref.Ref,
	installationID int64,
) (string, time.Time, error) {
	return mintInstallationToken(ctx, githubapp.APIBaseForHost(host), appID, privateKey, installationID)
}

func mintInstallationToken(
	ctx context.Context,
	apiBase string,
	appID int64,
	privateKey secretref.Ref,
	installationID int64,
) (string, time.Time, error) {
	key, err := LoadPrivateKey(privateKey)
	if err != nil {
		return "", time.Time{}, err
	}
	appJWT, err := githubapp.SignAppJWT(appID, key, time.Now())
	if err != nil {
		return "", time.Time{}, err
	}
	token, err := githubapp.NewClientWithBase(apiBase, githubapp.WithTransport(tracing.HTTPTransport(nil))).CreateInstallationToken(ctx, appJWT, installationID, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	return token.Token, token.ExpiresAt, nil
}

package httpapi

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/ktrysmt/go-bitbucket"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform/bitbucketdc"
	"go.kenn.io/forge/platform/gitealike"
	"go.kenn.io/forge/platform/github"
)

func providerStatus(err error) int {
	if e, ok := errors.AsType[*gitealike.HTTPError](err); ok {
		return e.StatusCode
	}
	if e, ok := errors.AsType[*gitlab.ErrorResponse](err); ok {
		if e.StatusCode != 0 {
			return e.StatusCode
		}
		return responseStatus(e.Response)
	}
	if e, ok := errors.AsType[*bitbucket.UnexpectedResponseStatusError](err); ok {
		return e.StatusCode
	}
	if e, ok := errors.AsType[*bitbucketdc.HTTPError](err); ok {
		return e.StatusCode
	}
	return github.StatusCode(err)
}

// ProviderReason returns only messages supplied by the provider, never transport errors.
func ProviderReason(err error) string {
	if e, ok := errors.AsType[interface {
		error
		ProviderReason() string
	}](err); ok {
		return cleanReason(0, e.ProviderReason())
	}
	if e, ok := errors.AsType[*gh.ErrorResponse](err); ok {
		return githubReason(e)
	}
	if e, ok := errors.AsType[*gh.RateLimitError](err); ok {
		return githubRateLimitReason(e.Response, e.Message)
	}
	if e, ok := errors.AsType[*gh.AbuseRateLimitError](err); ok {
		return githubRateLimitReason(e.Response, e.Message)
	}
	if e, ok := errors.AsType[*gitlab.ErrorResponse](err); ok {
		return gitLabReason(e)
	}
	if e, ok := errors.AsType[*gitealike.HTTPError](err); ok {
		message := strings.TrimSpace(e.Message)
		if message == "" && e.Err != nil {
			// Both SDKs return the parsed message as an ordinary error.
			message = strings.TrimSpace(e.Err.Error())
		}
		if strings.HasPrefix(strings.ToLower(message), "unknown api error") ||
			strings.HasPrefix(message, "body read on HTTP error") ||
			strings.HasPrefix(message, strconv.Itoa(e.StatusCode)) {
			return ""
		}
		return cleanReason(e.StatusCode, message)
	}
	if e, ok := errors.AsType[*bitbucket.UnexpectedResponseStatusError](err); ok {
		var body struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(e.Body, &body) == nil {
			return cleanReason(e.StatusCode, body.Error.Message)
		}
	}
	if e, ok := errors.AsType[*bitbucketdc.HTTPError](err); ok {
		var body struct {
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		if json.Unmarshal(e.Body, &body) == nil && len(body.Errors) > 0 {
			return cleanReason(e.StatusCode, body.Errors[0].Message)
		}
	}
	return ""
}

func githubRateLimited(err error) bool {
	if _, ok := errors.AsType[*gh.RateLimitError](err); ok {
		return true
	}
	_, ok := errors.AsType[*gh.AbuseRateLimitError](err)
	return ok
}

func githubRetryAt(err error) *time.Time {
	if e, ok := errors.AsType[*gh.RateLimitError](err); ok && !e.Rate.Reset.IsZero() {
		return &e.Rate.Reset.Time
	}
	if e, ok := errors.AsType[*gh.AbuseRateLimitError](err); ok && e.RetryAfter != nil {
		retryAt := time.Now().Add(*e.RetryAfter)
		return &retryAt
	}
	return nil
}

func githubRateLimitReason(resp *http.Response, message string) string {
	if strings.HasSuffix(message, ", not making remote request.") {
		return ""
	}
	return cleanReason(responseStatus(resp), message)
}

func responseStatus(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

var reasonURL = regexp.MustCompile(`(?i)\s*https?://\S*[^\s:.,;!?]`)

func cleanReason(status int, messages ...string) string {
	if status >= 500 || status/100 == 2 {
		return ""
	}
	var parts []string
	for _, message := range messages {
		message = strings.TrimSpace(reasonURL.ReplaceAllString(message, " (link in Copy details)"))
		if status != 0 {
			code := strconv.Itoa(status)
			if message == code {
				continue
			}
			message = strings.TrimPrefix(message, code+" ")
			if strings.EqualFold(message, http.StatusText(status)) {
				continue
			}
		}
		if message != "" && !strings.HasPrefix(message, "<") {
			parts = append(parts, message)
		}
	}
	return tokenauth.RedactKnownSecrets(strings.Join(parts, "; "))
}

// gitLabReason prefers OAuth's error_description over its error code.
func gitLabReason(e *gitlab.ErrorResponse) string {
	var body struct {
		Message          any    `json:"message"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if json.Unmarshal(e.Body, &body) != nil {
		return ""
	}
	return cleanReason(providerStatus(e), gitLabMessage(body.Message), cmp.Or(body.ErrorDescription, body.Error))
}

func gitLabMessage(value any) string {
	var parts []string
	switch v := value.(type) {
	case string:
		return v
	case []any:
		for _, item := range v {
			if msg := gitLabMessage(item); msg != "" {
				parts = append(parts, msg)
			}
		}
	case map[string]any:
		for _, field := range slices.Sorted(maps.Keys(v)) {
			if msg := gitLabMessage(v[field]); msg != "" {
				parts = append(parts, field+" "+msg)
			}
		}
	}
	return strings.Join(parts, "; ")
}

func githubReason(e *gh.ErrorResponse) string {
	status := responseStatus(e.Response)
	message := cleanReason(status, e.Message)
	var details []string
	for _, field := range e.Errors {
		detail := cleanReason(status, field.Message)
		if detail == "" && field.Code != "" {
			detail = field.Code
			if field.Field != "" {
				detail = field.Field + ": " + detail
			}
			detail = cleanReason(status, detail)
		}
		if detail != "" && detail != message && !slices.Contains(details, detail) {
			details = append(details, detail)
		}
	}
	if message != "" {
		details = append([]string{message}, details...)
	}
	return strings.Join(details, "; ")
}

package routepolicy

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"net/http"

	gitcmd "go.kenn.io/kit/git/cmd"

	"go.kenn.io/forge/internal/server/httpapi"
)

func gitDiscoveryOutput(
	ctx context.Context, dir string, args ...string,
) (string, error) {
	out, err := gitcmd.New().Output(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// WriteJSON writes v as JSON with the given HTTP status code. It encodes v
// before it writes the status, so a value that does not encode gets an internal
// error instead of a success with a broken body.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	writeJSONAs(w, "application/json", status, v)
}

func writeJSONAs(w http.ResponseWriter, contentType string, status int, v any) {
	// Like Huma responses, accept text with bytes from legacy encodings.
	body, err := json.Marshal(v, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		slog.Error("encode JSON response", "status", status, "err", err)
		WriteProblemResponse(w, nil)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	// This fails only when the client is gone, and then nobody reads an error.
	_, _ = w.Write(body)
}

// WriteProblemResponse writes problem, or a plain internal error if it is nil.
func WriteProblemResponse(w http.ResponseWriter, problem *httpapi.ProblemError) {
	if problem == nil {
		problem = httpapi.NewProblem(
			http.StatusInternalServerError,
			httpapi.CodeInternalError,
			"internal error",
			nil,
		)
	}
	writeJSONAs(w, "application/problem+json", problem.Status, problem)
}

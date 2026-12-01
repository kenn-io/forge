package workspaceapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"
	"go.kenn.io/kit/fslink"

	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// acpMediaPreviews delivers agent-side media references as browser-readable
// content. Resolve them on the execution host, including saved transcripts,
// without changing the references stored by the ACP owner.
func acpMediaPreviews(data []byte) []byte {
	// Skip JSON decoding frames that carry no resolvable media references.
	if !bytes.Contains(data, []byte("resource_link")) &&
		!bytes.Contains(data, []byte("kenn-forge:")) &&
		!bytes.Contains(data, []byte("![")) {
		return data
	}
	var frame map[string]jsontext.Value
	if json.Unmarshal(data, &frame) != nil {
		return data
	}
	changed := false
	if raw, ok := frame["messages"]; ok {
		var messages []localruntime.ACPMessage
		if json.Unmarshal(raw, &messages) == nil && acpMessageMediaPreviews(messages) {
			encoded, err := json.Marshal(messages)
			if err == nil {
				frame["messages"] = encoded
				changed = true
			}
		}
	}
	if raw, ok := frame["updates"]; ok {
		updated := acpMediaPreviews(raw)
		if !bytes.Equal(raw, updated) {
			frame["updates"] = updated
			changed = true
		}
	}
	if raw, ok := frame["history"]; ok {
		var history localruntime.ACPHistory
		if json.Unmarshal(raw, &history) == nil && acpMessageMediaPreviews(history.Messages) {
			encoded, err := json.Marshal(history)
			if err == nil {
				frame["history"] = encoded
				changed = true
			}
		}
	}
	if changed {
		if encoded, err := json.Marshal(frame); err == nil {
			return encoded
		}
	}
	return data
}

func acpMessageMediaPreviews(messages []localruntime.ACPMessage) bool {
	changed := false
	for i := range messages {
		if acpContentMediaPreview(messages[i].Content) {
			changed = true
		}
		for j := range messages[i].Images {
			if acpContentMediaPreview(&messages[i].Images[j]) {
				changed = true
			}
		}
		for j := range messages[i].ToolContent {
			if acpContentMediaPreview(messages[i].ToolContent[j].Content) {
				changed = true
			}
		}
		if acpMarkdownMediaPreviews(&messages[i]) {
			changed = true
		}
	}
	return changed
}

// acpMarkdownMediaPreviews resolves local image, video, and audio paths
// embedded in Markdown image syntax inside assistant and thought messages.
// Message text is preserved verbatim so copying and saved transcripts stay
// clean; resolved payloads travel in InlineMedia keyed by Markdown destination.
func acpMarkdownMediaPreviews(message *localruntime.ACPMessage) bool {
	if (message.Role != "assistant" && message.Role != "thought") || !strings.Contains(message.Text, "![") {
		return false
	}
	source := []byte(message.Text)
	doc := parser.New().Parse(source)
	var seen map[string]struct{}
	var resolved map[string]localruntime.ACPContent
	_ = ast.Walk(doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		img, ok := node.(*ast.Image)
		if !ok {
			return ast.WalkContinue, nil
		}
		dest := img.Destination.Value(source)
		if dest == "" {
			return ast.WalkContinue, nil
		}
		if _, checked := seen[dest]; checked {
			return ast.WalkContinue, nil
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		seen[dest] = struct{}{}
		content, ok := acpResolveLocalMediaDestination(dest)
		if !ok {
			return ast.WalkContinue, nil
		}
		if resolved == nil {
			resolved = make(map[string]localruntime.ACPContent)
		}
		resolved[dest] = content
		return ast.WalkContinue, nil
	})
	if len(resolved) == 0 {
		return false
	}
	if message.InlineMedia == nil {
		message.InlineMedia = resolved
	} else {
		maps.Copy(message.InlineMedia, resolved)
	}
	return true
}

func acpResolveLocalMediaDestination(dest string) (localruntime.ACPContent, bool) {
	// Protocol-relative URLs (//host/path) are network URLs, not local paths.
	if strings.HasPrefix(dest, "//") {
		return localruntime.ACPContent{}, false
	}
	if path, ok := acpFileURIPath(dest); ok {
		content := localruntime.ACPContent{URI: path, Name: filepath.Base(path)}
		if acpLocalMediaPreview(&content, path) {
			return content, true
		}
		return localruntime.ACPContent{}, false
	}
	if !filepath.IsAbs(dest) {
		return localruntime.ACPContent{}, false
	}
	content := localruntime.ACPContent{URI: dest, Name: filepath.Base(dest)}
	if acpLocalMediaPreview(&content, dest) {
		return content, true
	}
	if strings.Contains(dest, "%") {
		if unescaped, err := url.PathUnescape(dest); err == nil && unescaped != dest && filepath.IsAbs(unescaped) {
			content = localruntime.ACPContent{URI: unescaped, Name: filepath.Base(unescaped)}
			if acpLocalMediaPreview(&content, unescaped) {
				return content, true
			}
		}
	}
	return localruntime.ACPContent{}, false
}

func acpFileURIPath(raw string) (string, bool) {
	if len(raw) < len("file://") || !strings.EqualFold(raw[:len("file://")], "file://") {
		return "", false
	}
	uri, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(uri.Scheme, "file") {
		return "", false
	}
	if uri.Host != "" && !strings.EqualFold(uri.Host, "localhost") {
		return "", false
	}
	path := uri.Path
	if runtime.GOOS == "windows" && len(path) >= 3 && path[0] == '/' &&
		((path[1] >= 'A' && path[1] <= 'Z') || (path[1] >= 'a' && path[1] <= 'z')) && path[2] == ':' {
		path = filepath.FromSlash(path[1:])
	}
	if !filepath.IsAbs(path) {
		return "", false
	}
	return path, true
}

// acpContentMediaPreview resolves a local file reference into inline media:
// an ACP resource link or the kenn_forge_show_media descriptor, which Claude
// agents can only return as text. ACP has no video block, so video becomes an
// embedded blob resource.
func acpContentMediaPreview(content *localruntime.ACPContent) bool {
	if content == nil {
		return false
	}
	switch content.Type {
	case "resource_link":
		path := content.URI
		if !filepath.IsAbs(path) {
			uri, err := url.Parse(path)
			if err != nil || uri.Scheme != "file" {
				return false
			}
			path = uri.Path
		}
		return acpLocalMediaPreview(content, path)
	case "text":
		var descriptor mcpserver.MediaDescriptor
		if json.Unmarshal([]byte(content.Text), &descriptor) != nil || descriptor.Kind != mcpserver.MediaDescriptorKind || !filepath.IsAbs(descriptor.Path) {
			return false
		}
		// A missing or replaced file still shows where the agent left it.
		*content = localruntime.ACPContent{Type: "resource_link", URI: descriptor.Path, Name: filepath.Base(descriptor.Path), Title: descriptor.Title}
		acpLocalMediaPreview(content, descriptor.Path)
		return true
	default:
		return false
	}
}

func acpLocalMediaPreview(content *localruntime.ACPContent, path string) bool {
	// Accept symlinks, then read only a regular file: a pipe or device could
	// block or never end.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	data, err := fslink.ReadFile(resolved)
	if err != nil {
		return false
	}
	mediaType := previewMediaType(path, data)
	family, _, _ := strings.Cut(mediaType, "/")
	switch family {
	case "image", "audio":
		content.Type = family
	case "video":
		content.Type = "resource"
	default:
		return false
	}
	content.MimeType = mediaType
	content.Data = base64.StdEncoding.EncodeToString(data)
	content.Size = new(len(data))
	return true
}

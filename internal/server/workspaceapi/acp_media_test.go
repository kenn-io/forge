package workspaceapi

import (
	"encoding/base64"
	"encoding/json/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

func TestACPMediaPreviewInlinesLocalVideoAndAudio(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	root := t.TempDir()
	webm := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81, 0x01}
	mp4 := append([]byte{0, 0, 0, 0x18}, []byte("ftypmp42\x00\x00\x00\x00mp42isom")...)
	wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
	write := func(name string, data []byte) string {
		path := filepath.Join(root, name)
		require.NoError(os.WriteFile(path, data, 0o600))
		return path
	}
	recording := write("recording.webm", webm)
	demo := write("before-after.mp4", mp4)
	voice := write("note.wav", wav)
	descriptor := func(path, title string) string {
		data, err := json.Marshal(mcpserver.MediaDescriptor{Kind: mcpserver.MediaDescriptorKind, Path: path, Title: title, MimeType: "video/mp4"})
		require.NoError(err)
		return string(data)
	}

	linked := &localruntime.ACPContent{Type: "resource_link", URI: recording}
	require.True(acpContentMediaPreview(linked))
	assert.Equal("resource", linked.Type)
	assert.Equal("video/webm", linked.MimeType)
	assert.Equal(base64.StdEncoding.EncodeToString(webm), linked.Data)

	audio := &localruntime.ACPContent{Type: "resource_link", URI: voice}
	require.True(acpContentMediaPreview(audio))
	assert.Equal("audio", audio.Type)
	assert.True(strings.HasPrefix(audio.MimeType, "audio/"), audio.MimeType)

	// The text descriptor is the only way a Claude agent's tool result can
	// reference a file.
	shown := &localruntime.ACPContent{Type: "text", Text: descriptor(demo, "Before and after")}
	require.True(acpContentMediaPreview(shown))
	assert.Equal("resource", shown.Type)
	assert.Equal("video/mp4", shown.MimeType)
	assert.Equal(demo, shown.URI)
	assert.Equal("Before and after", shown.Title)
	assert.Equal(base64.StdEncoding.EncodeToString(mp4), shown.Data)

	missing := filepath.Join(root, "deleted.mp4")
	gone := &localruntime.ACPContent{Type: "text", Text: descriptor(missing, "Demo")}
	require.True(acpContentMediaPreview(gone))
	assert.Equal(localruntime.ACPContent{Type: "resource_link", URI: missing, Name: "deleted.mp4", Title: "Demo"}, *gone)

	for _, text := range []string{`{"kind":"other","path":"` + demo + `"}`, "plain text", descriptor("relative.mp4", "")} {
		content := &localruntime.ACPContent{Type: "text", Text: text}
		assert.False(acpContentMediaPreview(content), text)
		assert.Equal(text, content.Text)
	}
}

func TestACPMediaPreviewsResolvesEscapedDescriptor(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	root := t.TempDir()
	mp4 := append([]byte{0, 0, 0, 0x18}, []byte("ftypmp42\x00\x00\x00\x00mp42isom")...)
	demo := filepath.Join(root, "clip.mp4")
	require.NoError(os.WriteFile(demo, mp4, 0o600))

	// Media descriptors inside tool text may contain JSON-escaped slashes.
	escapedDescriptor := `{"kind":"kenn-forge:\/\/media\/local","path":` + `"` + filepath.ToSlash(demo) + `","title":"Clip"}`
	frame, err := json.Marshal(map[string]any{
		"updates": map[string]any{
			"messages": []localruntime.ACPMessage{{
				ID:   "m2",
				Role: "tool",
				ToolContent: []localruntime.ACPToolContent{{
					Type:    "content",
					Content: &localruntime.ACPContent{Type: "text", Text: escapedDescriptor},
				}},
			}},
		},
	})
	require.NoError(err)
	resolved := acpMediaPreviews(frame)
	assert.Contains(string(resolved), base64.StdEncoding.EncodeToString(mp4))
}

func TestACPMediaPreviewsResolvesMarkdownLocalMedia(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	root := t.TempDir()

	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10"><rect width="20" height="10" fill="red"/></svg>`)
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'}
	mp4 := append([]byte{0, 0, 0, 0x18}, []byte("ftypmp42\x00\x00\x00\x00mp42isom")...)
	wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")

	write := func(name string, data []byte) string {
		path := filepath.Join(root, name)
		require.NoError(os.WriteFile(path, data, 0o600))
		return path
	}
	previewShot := write("panel preview.svg", svg)
	spacedShot := write("summary chart.png", png)
	refShot := write("ref.png", png)
	clip := write("demo.mp4", mp4)
	voice := write("note.wav", wav)
	plainText := write("secret.txt", []byte("not media"))
	fencedShot := write("fenced.png", png)
	inlineCodeShot := write("inline-code.png", png)

	fileURI := (&url.URL{Scheme: "file", Path: previewShot}).String()
	percentPath := strings.ReplaceAll(spacedShot, " ", "%20")

	assistantText := strings.Join([]string{
		"Rendered the preview.",
		"",
		"![Panel preview](<" + previewShot + ">)",
		"![File URI](" + fileURI + ` "Preview title")`,
		"![Spaced](" + percentPath + ")",
		"![Reference][ref-img]",
		"![Clip](" + clip + ")",
		"![Note](" + voice + ")",
		"![Non-media](" + plainText + ")",
		"![Missing](" + filepath.Join(root, "missing.png") + ")",
		"![Remote](https://example.com/panel.png)",
		"![Protocol relative](//example.com/panel.png)",
		"![Relative](relative.png)",
		"",
		"```markdown",
		"![Fenced](" + fencedShot + ")",
		"```",
		"",
		"Inline example: `![Inline code](" + inlineCodeShot + ")`",
		"",
		"[ref-img]: " + refShot,
	}, "\n")

	userText := "![User plain text](" + refShot + ")"
	thoughtText := "Inspecting ![Thought shot](" + refShot + ")"

	stateFrame, err := json.Marshal(localruntime.ACPState{
		Messages: []localruntime.ACPMessage{
			{ID: "u1", Role: "user", Text: userText},
			{ID: "t1", Role: "thought", Text: thoughtText},
			{ID: "a1", Role: "assistant", Text: assistantText},
		},
		Connected: true,
	})
	require.NoError(err)

	resolvedFrame := acpMediaPreviews(stateFrame)
	var state localruntime.ACPState
	require.NoError(json.Unmarshal(resolvedFrame, &state))
	require.Len(state.Messages, 3)

	// User messages render as plain text, not Markdown, so their text is never resolved.
	assert.Equal(userText, state.Messages[0].Text)
	assert.Empty(state.Messages[0].InlineMedia)

	// Thought messages render as Markdown and resolve local media.
	assert.Equal(thoughtText, state.Messages[1].Text)
	require.Contains(state.Messages[1].InlineMedia, refShot)
	assert.Equal("image", state.Messages[1].InlineMedia[refShot].Type)
	assert.Equal(base64.StdEncoding.EncodeToString(png), state.Messages[1].InlineMedia[refShot].Data)

	// Assistant text stays verbatim while local Markdown media resolves into InlineMedia.
	assistant := state.Messages[2]
	assert.Equal(assistantText, assistant.Text)
	require.Len(assistant.InlineMedia, 6)

	assert.Equal("image", assistant.InlineMedia[previewShot].Type)
	assert.Equal("image/svg+xml", assistant.InlineMedia[previewShot].MimeType)
	assert.Equal(base64.StdEncoding.EncodeToString(svg), assistant.InlineMedia[previewShot].Data)

	assert.Equal("image", assistant.InlineMedia[fileURI].Type)
	assert.Equal("image/svg+xml", assistant.InlineMedia[fileURI].MimeType)
	assert.Equal(base64.StdEncoding.EncodeToString(svg), assistant.InlineMedia[fileURI].Data)

	assert.Equal("image", assistant.InlineMedia[percentPath].Type)
	assert.Equal("image/png", assistant.InlineMedia[percentPath].MimeType)
	assert.Equal(base64.StdEncoding.EncodeToString(png), assistant.InlineMedia[percentPath].Data)

	assert.Equal("image", assistant.InlineMedia[refShot].Type)
	assert.Equal(base64.StdEncoding.EncodeToString(png), assistant.InlineMedia[refShot].Data)

	assert.Equal("resource", assistant.InlineMedia[clip].Type)
	assert.Equal("video/mp4", assistant.InlineMedia[clip].MimeType)
	assert.Equal(base64.StdEncoding.EncodeToString(mp4), assistant.InlineMedia[clip].Data)

	assert.Equal("audio", assistant.InlineMedia[voice].Type)
	assert.True(strings.HasPrefix(assistant.InlineMedia[voice].MimeType, "audio/"), assistant.InlineMedia[voice].MimeType)
	assert.Equal(base64.StdEncoding.EncodeToString(wav), assistant.InlineMedia[voice].Data)

	// Non-media files, missing files, remote URLs, and code examples must not resolve.
	assert.NotContains(assistant.InlineMedia, plainText)
	assert.NotContains(assistant.InlineMedia, fencedShot)
	assert.NotContains(assistant.InlineMedia, inlineCodeShot)
	assert.NotContains(assistant.InlineMedia, "https://example.com/panel.png")
	assert.NotContains(assistant.InlineMedia, "//example.com/panel.png")
	assert.NotContains(assistant.InlineMedia, "relative.png")
}

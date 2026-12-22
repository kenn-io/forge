package config

import (
	"bytes"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	v2 "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

type table = map[string]any

func encodeConfig(f configFile) ([]byte, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(f); err != nil {
		return nil, fmt.Errorf("encoding config: %w", err)
	}
	return buf.Bytes(), nil
}

func configValues(f configFile) (table, error) {
	data, err := encodeConfig(f)
	if err != nil {
		return nil, err
	}
	var values table
	_, err = toml.Decode(string(data), &values)
	return values, err
}

func editConfig(path string, data []byte, after configFile, overrides Overrides) ([]byte, error) {
	original := data
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	disk, err := decodeConfig(path, data, overrides)
	if err != nil {
		return nil, err
	}
	// Apply the same normalization, but allow the save to repair invalid settings.
	_ = disk.Validate()
	before, err := disk.fileForm(path)
	if err != nil {
		return nil, err
	}
	old, err := configValues(before)
	if err != nil {
		return nil, err
	}
	next, err := configValues(after)
	if err != nil {
		return nil, err
	}
	// Compare the raw upgrade separately so unknown fields never look deleted.
	if disk.upgradedRepositoryIDs || disk.upgradedRelay {
		upgraded, _, err := upgradeRepositoryIDs(string(data))
		if err != nil {
			return nil, err
		}
		upgraded, _, err = upgradeLegacyRelay(upgraded)
		if err != nil {
			return nil, err
		}
		var raw, converted table
		if _, err := toml.Decode(string(data), &raw); err != nil {
			return nil, err
		}
		if _, err := toml.Decode(upgraded, &converted); err != nil {
			return nil, err
		}
		data, err = editTOML(data, nil, raw, converted)
		if err != nil {
			return nil, err
		}
	}
	data, err = editTOML(data, nil, old, next)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(original, []byte("\ufeff")) {
		data = append([]byte("\ufeff"), data...)
	}
	_, err = decodeConfig(path, data, overrides)
	return data, err
}

func field(t table, key string) any {
	for k, v := range t {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

func sameRepository(a, b table) bool {
	for _, k := range []string{"platform", "provider", "platform_host"} {
		if field(a, k) != field(b, k) {
			return false
		}
	}
	for _, k := range []string{"platform_repo_id", "bitbucket_repository_uuid"} {
		x, y := field(a, k), field(b, k)
		if x != nil && y != nil && x != "" && y != "" && x != int64(0) && y != int64(0) && reflect.TypeOf(x) == reflect.TypeOf(y) {
			return x == y
		}
	}
	if field(a, "name") != nil && field(b, "name") != nil && field(a, "name") != "" && field(b, "name") != "" {
		return strings.EqualFold(fmt.Sprint(field(a, "owner")), fmt.Sprint(field(b, "owner"))) && strings.EqualFold(fmt.Sprint(field(a, "name")), fmt.Sprint(field(b, "name")))
	}
	return field(a, "repo_path") != nil && field(a, "repo_path") == field(b, "repo_path")
}

var rowKeys = map[string][]string{
	"agents":              {"key"},
	"quick_actions":       {"label", "agent"},
	"repo_presets":        {"name"},
	"pinned_filters":      {"query"},
	"relay":               {"url"},
	"external_context":    {"id"},
	"doc_folders":         {"id"},
	"members":             {"node_id"},
	"declared_spokes":     {"name"},
	"platforms":           {"type", "host"},
	"github_owner_tokens": {"host", "owner"},
	"github_apps":         {"host", "role", "owner"},
	"kata_projects":       {"daemon_id", "project_uid"},
}

func sameRow(name string, a, b table) bool {
	name = strings.ToLower(name)
	if name == "repos" {
		return sameRepository(a, b)
	}
	keys := rowKeys[name]
	if name == "github_apps" && (field(a, "owner") == nil || field(a, "owner") == "") {
		keys = append(keys, "app_id")
	}
	for _, k := range keys {
		x, y := field(a, k), field(b, k)
		if x != y && !((name == "quick_actions" || name == "github_apps") && strings.EqualFold(fmt.Sprint(x), fmt.Sprint(y))) {
			return false
		}
	}
	return len(keys) > 0
}

// Reserve exact matches before pairing edits. Never transfer a deleted row's
// unknown settings to a new row just because it occupies the same slot.
func matchRows(name string, old, next []table) []int {
	used := make([]bool, len(old))
	matches := make([]int, len(next))
	for i := range matches {
		matches[i] = -1
	}
	for _, exact := range []bool{true, false} {
		for i, row := range next {
			if matches[i] >= 0 {
				continue
			}
			for j, prior := range old {
				if !used[j] && (exact && reflect.DeepEqual(row, prior) || !exact && sameRow(name, row, prior)) {
					matches[i] = j
					used[j] = true
					break
				}
			}
		}
	}
	return matches
}

type keyPath []string

func (p keyPath) child(k string) keyPath { return append(slices.Clip(p), k) }
func (p keyPath) hasPrefix(q keyPath) bool {
	if len(p) < len(q) {
		return false
	}
	for i, k := range q {
		if !sameKey(q[:i], p[i], k) {
			return false
		}
	}
	return true
}

func sameKey(parent keyPath, a, b string) bool {
	if len(parent) > 0 && (strings.EqualFold(parent[len(parent)-1], "env") || strings.EqualFold(parent[len(parent)-1], "acp_options")) {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func changes(old, next table) []string {
	keys := maps.Clone(next)
	if keys == nil {
		keys = table{}
	}
	maps.Copy(keys, old)
	for k := range keys {
		if reflect.DeepEqual(old[k], next[k]) {
			delete(keys, k)
		}
	}
	return slices.Sorted(maps.Keys(keys))
}

func editTOML(data []byte, base keyPath, old, next table) ([]byte, error) {
	for _, k := range changes(old, next) {
		var err error
		data, err = editSetting(data, base.child(k), old[k], next[k])
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func newline(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

type statement struct {
	key        keyPath
	kind       unstable.Kind
	start, end int // whole lines, including the final newline
	leading    int // first immediately preceding comment
	section    int // number of key components supplied by the header
	comments   string
}

func nodeKey(base keyPath, n *unstable.Node) keyPath {
	for it := n.Key(); it.Next(); {
		base = base.child(string(it.Node().Data))
	}
	return base
}

func comments(n *unstable.Node, nl string) string {
	var out strings.Builder
	for ; n != nil; n = n.Next() {
		if n.Kind == unstable.Comment {
			out.Write(n.Data)
			out.WriteString(nl)
		}
		out.WriteString(comments(n.Child(), nl))
	}
	return out.String()
}

func statements(data []byte) ([]statement, error) {
	p := unstable.Parser{KeepComments: true}
	p.Reset(data)
	var section keyPath
	var result []statement
	nl := newline(data)
	for p.NextExpression() {
		n := p.Expression()
		if n.Kind == unstable.Comment {
			continue
		}
		it := n.Key()
		it.Next()
		pos := int(it.Node().Raw.Offset)
		s := statement{kind: n.Kind, start: bytes.LastIndexByte(data[:pos], '\n') + 1, comments: comments(n, nl)}
		if n.Kind == unstable.KeyValue {
			s.key = nodeKey(section, n)
			s.section = len(section)
			pos = int(n.Raw.Offset + n.Raw.Length)
		} else {
			section = nodeKey(nil, n)
			s.key = section
		}
		s.end = len(data)
		if i := bytes.IndexByte(data[pos:], '\n'); i >= 0 {
			s.end = pos + i + 1
		}
		s.leading = s.start
		for s.leading > 0 {
			i := bytes.LastIndexByte(data[:s.leading-1], '\n') + 1
			if !bytes.HasPrefix(bytes.TrimSpace(data[i:s.leading]), []byte("#")) {
				break
			}
			s.leading = i
		}
		result = append(result, s)
	}
	return result, p.Error()
}

func encodeValue(v any) (string, error) {
	var buf bytes.Buffer
	if err := v2.NewEncoder(&buf).SetTablesInline(true).Encode(table{"x": v}); err != nil {
		return "", err
	}
	return strings.TrimPrefix(strings.TrimSpace(buf.String()), "x = "), nil
}

func insert(data []byte, pos int, text string) []byte {
	nl := newline(data)
	if pos > 0 && data[pos-1] != '\n' {
		text = nl + text
	}
	return slices.Insert(data, pos, []byte(text)...)
}

func editSetting(data []byte, key keyPath, a, b any) ([]byte, error) {
	ss, err := statements(data)
	if err != nil {
		return nil, err
	}
	old, wasTable := a.(table)
	next, isTable := b.(table)
	from, wasList := a.([]table)
	to, isList := b.([]table)
	found := false
	for _, s := range slices.Backward(ss) {
		if len(s.key) != len(key) || !s.key.hasPrefix(key) || s.kind != unstable.KeyValue {
			continue
		}
		found = true
		if b == nil && (!wasTable || strings.EqualFold(key[len(key)-1], "relay")) {
			data = slices.Replace(data, s.start, s.end, []byte(s.comments)...)
		} else {
			line, err := editValue(data[s.start:s.end:s.end], key, a, b)
			if err != nil {
				return nil, err
			}
			data = slices.Replace(data, s.start, s.end, line...)
		}
	}
	if found {
		return data, nil
	}
	if wasTable && isList {
		// A legacy header only needs another pair of brackets.
		for _, s := range ss {
			if s.kind == unstable.Table && len(s.key) == len(key) && s.key.hasPrefix(key) {
				i := s.start + bytes.IndexByte(data[s.start:s.end], '[')
				j := i + bytes.IndexByte(data[i:s.end], ']')
				data = slices.Insert(data, j, ']')
				return slices.Insert(data, i, '['), nil
			}
		}
		data, err = editTOML(data, key, old, nil)
		if err != nil {
			return nil, err
		}
		return editSetting(data, key, nil, b)
	}
	if wasList || isList {
		return editBlocks(data, ss, key, from, to)
	}
	if wasTable || isTable {
		data, err = editTOML(data, key, old, next)
		if err != nil || isTable {
			return data, err
		}
		ss, err = statements(data)
		if err != nil {
			return nil, err
		}
		for _, s := range ss {
			if s.key.hasPrefix(key) && len(s.key) > len(key) {
				return data, nil
			}
		}
		for _, s := range slices.Backward(ss) {
			if s.kind == unstable.Table && s.key.hasPrefix(key) {
				data = slices.Replace(data, s.start, s.end, []byte(s.comments)...)
			}
		}
		return data, nil
	}
	if b == nil {
		return data, nil
	}
	val, err := encodeValue(b)
	if err != nil {
		return nil, err
	}
	base := key[:len(key)-1]
	pos, depth := -1, len(base)
	if len(base) == 0 {
		pos = 0
	}
	for _, s := range ss {
		if s.kind != unstable.KeyValue && len(s.key) == len(base) && s.key.hasPrefix(base) {
			pos, depth = s.end, len(base)
		}
		if s.kind == unstable.KeyValue && s.section <= len(base) && s.key.hasPrefix(base) && (s.section == len(base) || depth < len(base) || pos < 0) {
			pos, depth = s.end, s.section
			key = append(slices.Clone(s.key[:len(base)]), key[len(base)])
		}
	}
	nl := newline(data)
	prefix := ""
	if pos < 0 {
		pos = len(data)
		prefix = "[" + strings.Join(base, ".") + "]" + nl
	}
	name := key[len(key)-1]
	if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
		name = fmt.Sprintf("%q", name)
	}
	return insert(data, pos, prefix+strings.Join(key[depth:len(base)].child(name), ".")+" = "+val+nl), nil
}

// BurntSushi decodes inline arrays into []any and array tables into []table.
func inlineRows(v any) []table {
	if rows, ok := v.([]table); ok {
		return rows
	}
	items, _ := v.([]any)
	rows := make([]table, len(items))
	for i, item := range items {
		rows[i], _ = item.(table)
	}
	return rows
}

// Merge only the modeled differences into the original inline value. A
// structural change requires re-encoding, including keys Forge doesn't know.
func mergeValue(key keyPath, raw, a, b any) (any, bool) {
	if reflect.DeepEqual(a, b) {
		return raw, false
	}
	if next, ok := b.(table); ok || b == nil {
		old, _ := a.(table)
		src, _ := raw.(table)
		out := maps.Clone(src)
		if out == nil {
			return next, true
		}
		structural := false
		for _, k := range changes(old, next) {
			found := false
			for actual, v := range out {
				if !sameKey(key, k, actual) {
					continue
				}
				found = true
				if next[k] == nil {
					delete(out, actual)
					structural = true
					continue
				}
				value, changed := mergeValue(key.child(k), v, old[k], next[k])
				out[actual] = value
				structural = structural || changed
			}
			if !found && next[k] != nil {
				out[k] = next[k]
				structural = true
			}
		}
		return out, structural
	}
	if next, ok := b.([]table); ok {
		old, _ := a.([]table)
		rows := inlineRows(raw)
		out := make([]table, len(next))
		structural := len(rows) != len(next)
		for i, j := range matchRows(key[len(key)-1], old, next) {
			if j < 0 || j >= len(rows) {
				out[i] = next[i]
				structural = true
				continue
			}
			v, changed := mergeValue(key, rows[j], old[j], next[i])
			out[i] = v.(table)
			structural = structural || changed || i != j
		}
		return out, structural
	}
	return b, false
}

type replacement struct {
	start, end int
	text       string
}

func valueRange(line []byte, n *unstable.Node) (int, int) {
	it := n.Key()
	var start int
	for it.Next() {
		r := it.Node().Raw
		start = int(r.Offset + r.Length)
	}
	start += bytes.IndexByte(line[start:], '=') + 1
	for line[start] == ' ' || line[start] == '\t' {
		start++
	}
	return start, int(n.Raw.Offset + n.Raw.Length)
}

func inlineEdits(line []byte, n *unstable.Node, before, after any, edits *[]replacement) error {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	if n.Kind == unstable.KeyValue {
		if _, ok := after.([]table); ok || n.Value().Kind == unstable.InlineTable {
			return inlineEdits(line, n.Value(), before, after, edits)
		}
		val, err := encodeValue(after)
		if err != nil {
			return err
		}
		start, end := valueRange(line, n)
		if notes := comments(n.Value(), newline(line)); notes != "" {
			pos := bytes.LastIndexByte(line[:start], '\n') + 1
			*edits = append(*edits, replacement{pos, pos, notes})
		}
		*edits = append(*edits, replacement{start, end, val})
		return nil
	}
	i := 0
	for it := n.Children(); it.Next(); {
		child := it.Node()
		if child.Kind == unstable.Comment {
			continue
		}
		a, b := before, after
		if n.Kind == unstable.Array {
			a, b = inlineRows(before)[i], after.([]table)[i]
			i++
		} else {
			for _, k := range nodeKey(nil, child) {
				a, b = a.(table)[k], b.(table)[k]
			}
		}
		if err := inlineEdits(line, child, a, b, edits); err != nil {
			return err
		}
	}
	return nil
}

func editValue(line []byte, key keyPath, a, b any) ([]byte, error) {
	p := unstable.Parser{KeepComments: true}
	p.Reset(line)
	if !p.NextExpression() {
		return nil, p.Error()
	}
	n := p.Expression()
	start, end := valueRange(line, n)
	var raw table
	if _, err := toml.Decode("x = "+string(line[start:end]), &raw); err != nil {
		return nil, err
	}
	before := raw["x"]
	merged, structural := mergeValue(key, before, a, b)
	if b == nil && len(merged.(table)) == 0 {
		return []byte(comments(n, newline(line))), nil
	}
	if structural {
		val, err := encodeValue(merged)
		if err != nil {
			return nil, err
		}
		return []byte(comments(n.Value(), newline(line)) + string(line[:start]) + val + string(line[end:])), nil
	}
	var edits []replacement
	if err := inlineEdits(line, n, before, merged, &edits); err != nil {
		return nil, err
	}
	for _, e := range slices.Backward(edits) {
		line = slices.Replace(line, e.start, e.end, []byte(e.text)...)
	}
	return line, nil
}

// Edit each row in isolation so nested array tables belong to the right
// parent. Keep unrelated sections in their slots when rows move.
func editBlocks(data []byte, ss []statement, key keyPath, old, next []table) ([]byte, error) {
	type block struct {
		start, end int
		notes      string
	}
	var blocks []block
	for i := 0; i < len(ss); i++ {
		s := ss[i]
		if s.kind != unstable.ArrayTable || len(s.key) != len(key) || !s.key.hasPrefix(key) {
			continue
		}
		key = s.key
		b := block{s.leading, s.end, string(data[s.leading:s.start]) + s.comments}
		for i+1 < len(ss) && len(ss[i+1].key) > len(key) && ss[i+1].key.hasPrefix(key) {
			i++
			b.notes += string(data[b.end:ss[i].start]) + ss[i].comments
			b.end = ss[i].end
		}
		blocks = append(blocks, b)
	}
	matches := matchRows(key[len(key)-1], old, next)
	nl := newline(data)
	var rows []string
	for i, j := range matches {
		var prior table
		row := []byte("[[" + strings.Join(key, ".") + "]]" + nl)
		if j >= 0 && j < len(blocks) {
			prior = old[j]
			row = bytes.Clone(data[blocks[j].start:blocks[j].end])
		}
		row, err := editTOML(row, key, prior, next[i])
		if err != nil {
			return nil, err
		}
		rows = append(rows, string(row))
	}
	var out bytes.Buffer
	pos, cursor := 0, 0
	writeRow := func() {
		if out.Len() > 0 && out.Bytes()[out.Len()-1] != '\n' {
			out.WriteString(nl)
		}
		out.WriteString(rows[cursor])
		cursor++
	}
	for j, b := range blocks {
		out.Write(data[pos:b.start])
		pos = b.end
		if !slices.Contains(matches, j) {
			out.WriteString(b.notes)
			continue
		}
		for cursor < len(rows) && matches[cursor] < 0 {
			writeRow()
		}
		writeRow()
	}
	if len(blocks) == 0 {
		out.Write(data)
		pos = len(data)
	}
	for cursor < len(rows) {
		writeRow()
	}
	if pos < len(data) && out.Len() > 0 && out.Bytes()[out.Len()-1] != '\n' {
		out.WriteString(nl)
	}
	out.Write(data[pos:])
	return out.Bytes(), nil
}

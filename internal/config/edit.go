package config

import (
	"bytes"
	"errors"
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
	const marker = "\ufeff"
	bom := bytes.HasPrefix(data, []byte(marker))
	if bom {
		data = data[len(marker):]
	}
	disk, err := decodeConfig(path, data, overrides)
	if err != nil {
		return nil, err
	}
	if err := disk.Validate(); err != nil {
		return nil, err
	}
	before, err := disk.fileForm(path)
	if err != nil {
		return nil, err
	}
	// Compare against the recipe on disk even when the requested model
	// already matches the upgraded default.
	if disk.originalEmbeddings != nil {
		before.Embeddings, before.LocalEmbeddings = disk.originalEmbeddings, disk.originalLocalEmbeddings
	}
	old, err := configValues(before)
	if err != nil {
		return nil, err
	}
	next, err := configValues(after)
	if err != nil {
		return nil, err
	}
	// Kit encodes even an empty base_url. Drop the old Ollama address
	// entirely when switching to local discovery.
	if disk.originalEmbeddings != nil && disk.originalEmbeddings.BaseURL != "" && after.Embeddings != nil && after.Embeddings.BaseURL == "" {
		delete(next["embeddings"].(table), "base_url")
	}
	// Compare the raw upgrade separately so unknown fields never look deleted.
	if disk.upgradedRepositoryIDs || disk.upgradedRelay {
		data, err = editUpgrades(data)
		if err != nil {
			return nil, err
		}
	}
	data, err = editTOML(data, nil, old, next)
	if err != nil {
		return nil, err
	}
	if bom {
		data = append([]byte(marker), data...)
	}
	_, err = decodeConfig(path, data, overrides)
	return data, err
}

func editUpgrades(data []byte) ([]byte, error) {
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
	return editTOML(data, nil, raw, converted)
}

func field(t table, key string) any {
	for k, v := range t {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

var rowKeys = map[string][]string{
	"repos":               {"platform", "platform_host", "owner", "name", "repo_path"},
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
	keys := rowKeys[strings.ToLower(name)]
	for _, k := range keys {
		if field(a, k) != field(b, k) {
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
	for _, match := range []func(table, table) bool{
		func(a, b table) bool { return reflect.DeepEqual(a, b) },
		func(a, b table) bool { return sameRow(name, a, b) },
	} {
		for i, row := range next {
			if matches[i] >= 0 {
				continue
			}
			for j, prior := range old {
				if !used[j] && match(row, prior) {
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
	if len(parent) > 0 && strings.EqualFold(parent[len(parent)-1], "acp_options") {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return a == b || (len(parent) == 0 || !strings.EqualFold(parent[len(parent)-1], "env")) && strings.EqualFold(a, b)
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
	lead       int // start of the comment lines directly above
	tail       int // end of the last comment line before the next lead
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
		floor := 0
		if len(result) > 0 {
			floor = result[len(result)-1].end
		}
		s.lead = leadStart(data, floor, s.start)
		result = append(result, s)
	}
	for i := range result {
		limit := len(data)
		if i+1 < len(result) {
			limit = result[i+1].lead
		}
		result[i].tail = tailEnd(data, result[i].end, limit)
	}
	if err, ok := errors.AsType[*unstable.ParserError](p.Error()); ok {
		pos := p.Shape(p.Range(err.Highlight)).Start
		return nil, fmt.Errorf("line %d, column %d: %w", pos.Line, pos.Column, err)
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
		if b == nil {
			data = slices.Replace(data, s.start, s.end, []byte(s.comments)...)
		} else {
			line, err := editValue(data[s.start:s.end:s.end], b)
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
		data, err = editSetting(data, key, a, nil)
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
	return insertSetting(data, ss, key, val)
}

func insertSetting(data []byte, ss []statement, key keyPath, val string) ([]byte, error) {
	base := key[:len(key)-1]
	pos, depth := -1, len(base)
	if len(base) == 0 {
		pos = len(data)
	}
	for _, s := range ss {
		if len(base) == 0 && s.kind != unstable.KeyValue {
			pos = min(pos, s.start)
			break
		}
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

func editValue(line []byte, b any) ([]byte, error) {
	p := unstable.Parser{KeepComments: true}
	p.Reset(line)
	if !p.NextExpression() {
		return nil, p.Error()
	}
	n := p.Expression()
	start, end := valueRange(line, n)
	val, err := encodeValue(b)
	if err != nil {
		return nil, err
	}
	return []byte(comments(n.Value(), newline(line)) + string(line[:start]) + val + string(line[end:])), nil
}

// leadStart stops at floor, the end of the previous statement, because a
// multiline string there can end with a line that looks like a comment.
func leadStart(data []byte, floor, start int) int {
	for start > floor {
		prev := bytes.LastIndexByte(data[:start-1], '\n') + 1
		if !bytes.HasPrefix(bytes.TrimSpace(data[prev:start]), []byte("#")) {
			break
		}
		start = prev
	}
	return start
}

// tailEnd skips blank lines before limit, so commented-out entries and
// settings stay with the statement they follow.
func tailEnd(data []byte, start, limit int) int {
	last := bytes.LastIndexByte(data[start:limit], '#')
	if last < 0 {
		return start
	}
	if i := bytes.IndexByte(data[start+last:limit], '\n'); i >= 0 {
		return start + last + i + 1
	}
	return limit
}

type rowBlock struct {
	statement
	row, rest []byte
}

// Keep unrelated sections in their slot. On deletion, keep the row's comments too.
// Returns the comments after the last statement.
func (b *rowBlock) split(data []byte, ss []statement, emit func([]byte, int, statement)) []byte {
	pos := b.start
	for _, s := range ss {
		if s.start >= pos && s.end <= b.end && s.key.hasPrefix(b.key) {
			emit(data, pos, s)
			pos = s.end
		}
	}
	return data[pos:b.end]
}

func (b *rowBlock) deleteStatement(data []byte, pos int, s statement) {
	b.rest = append(b.rest, data[pos:s.start]...)
	b.rest = append(b.rest, s.comments...)
}

func (b *rowBlock) moveStatement(data []byte, pos int, s statement) {
	start := max(pos, s.lead)
	b.rest = append(b.rest, data[pos:start]...)
	b.row = append(b.row, data[start:s.end]...)
}

func renderBlock(blocks []rowBlock, key keyPath, old []table, next table, j int, nl string) ([]byte, error) {
	if j < 0 {
		return editTOML([]byte("[["+strings.Join(key, ".")+"]]"+nl), key, nil, next)
	}
	block := blocks[j]
	return editTOML(block.row, block.key, old[j], next)
}

func rowBlocks(data []byte, ss []statement, key keyPath, matches []int) []rowBlock {
	var blocks []rowBlock
	for _, s := range ss {
		if !s.key.hasPrefix(key) {
			continue
		}
		if len(s.key) == len(key) && s.kind == unstable.ArrayTable {
			s.start = s.lead
			blocks = append(blocks, rowBlock{statement: s})
		}
		if len(blocks) > 0 {
			blocks[len(blocks)-1].end = s.tail
		}
	}
	order := matches
	for i := range blocks {
		b := &blocks[i]
		if !slices.Contains(matches, i) {
			b.rest = append(b.rest, b.split(data, ss, b.deleteStatement)...)
			continue
		}
		for order[0] < 0 {
			order = order[1:]
		}
		if order[0] == i {
			b.row = bytes.Clone(data[b.start:b.end])
		} else {
			b.row = append(b.row, b.split(data, ss, b.moveStatement)...)
		}
		order = order[1:]
	}
	return blocks
}

func editBlocks(data []byte, ss []statement, key keyPath, old, next []table) ([]byte, error) {
	// Replace preset membership as a whole, including duplicate entries.
	if key.hasPrefix(keyPath{"repo_presets", "repos"}) {
		old = []table{}
	}
	matches := matchRows(key[len(key)-1], old, next)
	blocks := rowBlocks(data, ss, key, matches)
	if len(blocks) > 0 {
		key = blocks[len(blocks)-1].key
	}
	var out bytes.Buffer
	pos, i := 0, 0
	nl := newline(data)
	for slot := 0; slot <= len(blocks); slot++ {
		var rest []byte
		if slot < len(blocks) {
			block := blocks[slot]
			out.Write(data[pos:block.start])
			pos, rest = block.end, block.rest
			if block.row == nil {
				out.Write(rest)
				continue
			}
		} else if len(blocks) == 0 {
			out.Write(data)
			pos = len(data)
		}
		// Fill each surviving slot with any insertions and the next matched row.
		for i < len(matches) {
			j := matches[i]
			row, err := renderBlock(blocks, key, old, next[i], j, nl)
			if err != nil {
				return nil, err
			}
			if out.Len() > 0 && out.Bytes()[out.Len()-1] != '\n' {
				out.WriteString(nl)
			}
			out.Write(row)
			if (pos < len(data) || len(rest) > 0) && !bytes.HasSuffix(row, []byte("\n")) {
				out.WriteString(nl)
			}
			i++
			if j >= 0 {
				out.Write(rest)
				break
			}
		}
	}
	out.Write(data[pos:])
	return out.Bytes(), nil
}

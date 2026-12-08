package workspace

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2/unstable"
)

// Range is a one-based range with UTF-16 columns and an exclusive end column.
type Range struct{ StartLine, StartColumn, EndLine, EndColumn int }

// ConfigLocations is an immutable index of positions in one lintai.toml file.
// The zero value locates nothing.
type ConfigLocations struct {
	// File is the path of the file that was read, with its directory resolved
	// to a physical path and its own base name. It is empty when nothing is
	// indexed.
	File string
	// defined holds the explicit definition of each path: a value, or a table
	// header that names the path.
	defined map[string]Range
	// created holds the first table header or dotted key that creates each
	// path without defining it.
	created    map[string]Range
	entries    map[string]Range
	entriesKey *Range
}

// Entry returns the element of [rules].entries whose text is entry, or the
// entries key when no element has that text.
func (l ConfigLocations) Entry(entry string) (Range, bool) {
	if found, ok := l.entries[entry]; ok {
		return found, true
	}
	if l.entriesKey != nil {
		return *l.entriesKey, true
	}
	return Range{}, false
}

// RuleTable returns the table that defines rule id: its [rule."<id>"] header or
// value when there is one, otherwise the first subtable header or dotted key
// that creates it.
func (l ConfigLocations) RuleTable(id string) (Range, bool) {
	return l.lookup([]string{"rule", id})
}

// Option returns the value at pointer in the options of rule id, or the value
// at its longest existing prefix, or the options table, or the rule table.
// pointer is a JSON pointer (RFC 6901) into the options object.
func (l ConfigLocations) Option(id, pointer string) (Range, bool) {
	path := []string{"rule", id, "options"}
	if segments, ok := pointerSegments(pointer); ok {
		path = append(path, segments...)
	}
	for length := len(path); length >= 3; length-- {
		if found, ok := l.lookup(path[:length]); ok {
			return found, true
		}
	}
	return l.RuleTable(id)
}

func (l ConfigLocations) lookup(path []string) (Range, bool) {
	key := pathKey(path)
	if found, ok := l.defined[key]; ok {
		return found, true
	}
	found, ok := l.created[key]
	return found, ok
}

func pointerSegments(pointer string) ([]string, bool) {
	if pointer == "" {
		return nil, true
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false
	}
	segments := strings.Split(pointer[1:], "/")
	for index, segment := range segments {
		segments[index] = strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
	}
	return segments, true
}

func pathKey(path []string) string {
	var builder strings.Builder
	for _, segment := range path {
		builder.WriteString(strconv.Quote(segment))
		builder.WriteByte('.')
	}
	return builder.String()
}

// indexConfigLocations indexes the [rules].entries elements and the rule
// tables of data. A position parser failure gives an empty index.
func indexConfigLocations(file string, data []byte) (locations ConfigLocations) {
	defer func() {
		if recover() != nil {
			locations = ConfigLocations{}
		}
	}()
	indexer := locationIndexer{
		data:    data,
		lines:   lineStarts(data),
		defined: map[string]Range{},
		created: map[string]Range{},
		entries: map[string]Range{},
	}
	var parser unstable.Parser
	parser.Reset(data)
	// table is the key of the current table header. inTable is false before
	// the first header and stays true under an array of tables, whose
	// key-values are not indexed.
	var table []string
	inTable := false
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table:
			keys, first, last := keyPath(expression.Key())
			start, end := indexer.headerBounds(first, last, 1)
			table, inTable = keys, true
			indexer.createParents(keys, start, end)
			indexer.define(keys, start, end)
		case unstable.ArrayTable:
			keys, first, last := keyPath(expression.Key())
			start, end := indexer.headerBounds(first, last, 2)
			indexer.createParents(keys, start, end)
			// The decoder rejects arrays of tables under rule options, so
			// nothing below one is indexed.
			table, inTable = nil, true
		case unstable.KeyValue:
			if table != nil || !inTable {
				indexer.keyValue(table, expression)
			}
		}
	}
	if parser.Error() != nil || indexer.failed {
		return ConfigLocations{}
	}
	locations = ConfigLocations{defined: indexer.defined, created: indexer.created, entries: indexer.entries, entriesKey: indexer.entriesKey}
	locations.File = file
	return locations
}

type locationIndexer struct {
	data       []byte
	lines      []int
	defined    map[string]Range
	created    map[string]Range
	entries    map[string]Range
	entriesKey *Range
	failed     bool
}

func keyPath(iterator unstable.Iterator) (path []string, first, last *unstable.Node) {
	for iterator.Next() {
		node := iterator.Node()
		if first == nil {
			first = node
		}
		last = node
		path = append(path, string(node.Data))
	}
	return path, first, last
}

func indexed(path []string) bool {
	switch {
	case len(path) >= 2 && path[0] == "rule":
		return true
	case len(path) == 2 && path[0] == "rules" && path[1] == "entries":
		return true
	}
	return false
}

func (x *locationIndexer) define(path []string, start, end int) {
	if !indexed(path) {
		return
	}
	key := pathKey(path)
	if _, ok := x.defined[key]; !ok {
		x.defined[key] = x.rangeOf(start, end)
	}
}

// createParents records the first definition that creates each proper prefix
// of path.
func (x *locationIndexer) createParents(path []string, start, end int) {
	for length := 2; length < len(path); length++ {
		if !indexed(path[:length]) {
			continue
		}
		key := pathKey(path[:length])
		if _, ok := x.created[key]; !ok {
			x.created[key] = x.rangeOf(start, end)
		}
	}
}

// headerBounds returns the range of a table header from its brackets, which
// the position parser does not report.
func (x *locationIndexer) headerBounds(first, last *unstable.Node, brackets int) (int, int) {
	start := int(first.Raw.Offset)
	for start > 0 && isBlank(x.data[start-1]) {
		start--
	}
	start -= brackets
	end := int(last.Raw.Offset + last.Raw.Length)
	for end < len(x.data) && isBlank(x.data[end]) {
		end++
	}
	end += brackets
	if start < 0 || end > len(x.data) {
		x.failed = true
		return 0, 0
	}
	return start, end
}

func (x *locationIndexer) keyValue(prefix []string, expression *unstable.Node) {
	path, first, last := keyPath(expression.Key())
	full := append(append([]string{}, prefix...), path...)
	keyStart := int(first.Raw.Offset)
	x.createParents(full, keyStart, int(expression.Raw.Offset+expression.Raw.Length))
	if len(full) == 2 && full[0] == "rules" && full[1] == "entries" {
		keyRange := x.rangeOf(keyStart, int(last.Raw.Offset+last.Raw.Length))
		x.entriesKey = &keyRange
	}
	start := x.valueStart(int(last.Raw.Offset + last.Raw.Length))
	x.value(full, expression.Value(), start)
}

// valueStart skips the '=' after a key.
func (x *locationIndexer) valueStart(position int) int {
	for position < len(x.data) && isBlank(x.data[position]) {
		position++
	}
	if position >= len(x.data) || x.data[position] != '=' {
		x.failed = true
		return len(x.data)
	}
	position++
	for position < len(x.data) && isBlank(x.data[position]) {
		position++
	}
	return position
}

// value indexes the value node that starts at start and returns its end.
func (x *locationIndexer) value(path []string, node *unstable.Node, start int) int {
	if x.failed || start >= len(x.data) {
		x.failed = true
		return len(x.data)
	}
	var end int
	switch node.Kind {
	case unstable.Array:
		if x.data[start] != '[' {
			x.failed = true
			return len(x.data)
		}
		position := start + 1
		index := 0
		children := node.Children()
		for children.Next() {
			child := children.Node()
			position = x.skipFill(position)
			if child.Kind != unstable.Array && child.Kind != unstable.InlineTable {
				position = int(child.Raw.Offset)
			}
			elementPath := append(append([]string{}, path...), strconv.Itoa(index))
			position = x.value(elementPath, child, position)
			if len(path) == 2 && path[0] == "rules" && path[1] == "entries" && child.Kind == unstable.String {
				if _, ok := x.entries[string(child.Data)]; !ok {
					x.entries[string(child.Data)] = x.rangeOf(int(child.Raw.Offset), int(child.Raw.Offset+child.Raw.Length))
				}
			}
			index++
		}
		end = x.containerEnd(start)
	case unstable.InlineTable:
		if x.data[start] != '{' {
			x.failed = true
			return len(x.data)
		}
		children := node.Children()
		for children.Next() {
			child := children.Node()
			if child.Kind == unstable.KeyValue {
				x.keyValue(path, child)
			}
		}
		end = x.containerEnd(start)
	default:
		start = int(node.Raw.Offset)
		end = int(node.Raw.Offset + node.Raw.Length)
	}
	if !x.failed {
		x.define(path, start, end)
	}
	return end
}

// skipFill skips white space, newlines, comments and commas between array
// elements.
func (x *locationIndexer) skipFill(position int) int {
	for position < len(x.data) {
		switch x.data[position] {
		case ' ', '\t', '\r', '\n', ',':
			position++
		case '#':
			for position < len(x.data) && x.data[position] != '\n' {
				position++
			}
		default:
			return position
		}
	}
	return position
}

// containerEnd returns the offset after the bracket that closes the array or
// inline table that starts at start. It skips strings and comments.
func (x *locationIndexer) containerEnd(start int) int {
	depth := 0
	position := start
	for position < len(x.data) {
		switch character := x.data[position]; character {
		case '[', '{':
			depth++
			position++
		case ']', '}':
			depth--
			position++
			if depth == 0 {
				return position
			}
		case '#':
			for position < len(x.data) && x.data[position] != '\n' {
				position++
			}
		case '"', '\'':
			position = x.stringEnd(position)
		default:
			position++
		}
	}
	x.failed = true
	return len(x.data)
}

// stringEnd returns the offset after the TOML string that starts at start.
func (x *locationIndexer) stringEnd(start int) int {
	quote := x.data[start]
	escapes := quote == '"'
	delimiter := 1
	if start+2 < len(x.data) && x.data[start+1] == quote && x.data[start+2] == quote {
		delimiter = 3
	}
	position := start + delimiter
	for position < len(x.data) {
		character := x.data[position]
		switch {
		case escapes && character == '\\':
			position += 2
		case character == quote:
			run := 0
			for position+run < len(x.data) && x.data[position+run] == quote {
				run++
			}
			if run >= delimiter {
				// A multi-line string may end with up to two quotes of its
				// content before its delimiter.
				return position + run
			}
			position += run
		default:
			position++
		}
	}
	x.failed = true
	return len(x.data)
}

func isBlank(character byte) bool { return character == ' ' || character == '\t' }

func lineStarts(data []byte) []int {
	starts := []int{0}
	for index, character := range data {
		if character == '\n' {
			starts = append(starts, index+1)
		}
	}
	return starts
}

func (x *locationIndexer) rangeOf(start, end int) Range {
	startLine, startColumn := x.position(start)
	endLine, endColumn := x.position(end)
	return Range{StartLine: startLine, StartColumn: startColumn, EndLine: endLine, EndColumn: endColumn}
}

// position converts a byte offset to a one-based line and UTF-16 column.
func (x *locationIndexer) position(offset int) (int, int) {
	line := 0
	low, high := 0, len(x.lines)-1
	for low <= high {
		middle := (low + high) / 2
		if x.lines[middle] <= offset {
			line, low = middle, middle+1
		} else {
			high = middle - 1
		}
	}
	column := 0
	for text := x.data[x.lines[line]:offset]; len(text) > 0; {
		r, size := utf8.DecodeRune(text)
		column += len(utf16.Encode([]rune{r}))
		text = text[size:]
	}
	return line + 1, column + 1
}

// configLocationFile returns the path of the configuration file with its
// directory resolved to a physical path.
func configLocationFile(absolute string) string {
	directory, err := PhysicalPath(filepath.Dir(absolute))
	if err != nil {
		return absolute
	}
	return filepath.Join(directory, filepath.Base(absolute))
}

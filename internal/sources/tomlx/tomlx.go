// Package tomlx is a small TOML (v1.0, https://toml.io/en/v1.0.0) reader for the config files
// sources parse (fly.toml, railway.toml). It decodes into plain maps (map[string]any, []any,
// string, int64, float64, bool; dates and times stay strings) and, through JSON, into structs.
// It supports everything those files use: tables, arrays of tables, dotted and quoted keys,
// all four string forms, numbers, booleans, arrays and inline tables. It's not a validator.
package tomlx

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Decode parses TOML into a map.
func Decode(data []byte) (map[string]any, error) {
	p := &parser{src: string(data), line: 1}
	root := map[string]any{}
	if err := p.document(root); err != nil {
		return nil, fmt.Errorf("toml: line %d: %w", p.line, err)
	}
	return root, nil
}

// Unmarshal parses TOML into v (a pointer to a struct with json tags).
func Unmarshal(data []byte, v any) error {
	m, err := Decode(data)
	if err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type parser struct {
	src  string
	pos  int
	line int
}

func (p *parser) eof() bool { return p.pos >= len(p.src) }

func (p *parser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.src[p.pos]
}

func (p *parser) next() byte {
	c := p.src[p.pos]
	p.pos++
	if c == '\n' {
		p.line++
	}
	return c
}

// skipSpace skips spaces and tabs (not newlines).
func (p *parser) skipSpace() {
	for !p.eof() && (p.peek() == ' ' || p.peek() == '\t') {
		p.pos++
	}
}

func (p *parser) skipComment() {
	if p.peek() == '#' {
		for !p.eof() && p.peek() != '\n' {
			p.pos++
		}
	}
}

// skipBlank skips whitespace, newlines and comments.
func (p *parser) skipBlank() {
	for !p.eof() {
		switch p.peek() {
		case ' ', '\t', '\r', '\n':
			p.next()
		case '#':
			p.skipComment()
		default:
			return
		}
	}
}

// endOfLine expects only whitespace and a comment before the newline.
func (p *parser) endOfLine() error {
	p.skipSpace()
	p.skipComment()
	if p.eof() {
		return nil
	}
	if p.peek() == '\r' {
		p.pos++
	}
	if p.eof() || p.peek() == '\n' {
		if !p.eof() {
			p.next()
		}
		return nil
	}
	return fmt.Errorf("unexpected %q after value", p.peek())
}

func (p *parser) document(root map[string]any) error {
	cur := root
	for {
		p.skipBlank()
		if p.eof() {
			return nil
		}
		switch {
		case strings.HasPrefix(p.src[p.pos:], "[["):
			p.pos += 2
			keys, err := p.key()
			if err != nil {
				return err
			}
			p.skipSpace()
			if !strings.HasPrefix(p.src[p.pos:], "]]") {
				return fmt.Errorf("expected ]] after array of tables")
			}
			p.pos += 2
			parent, err := walk(root, keys[:len(keys)-1])
			if err != nil {
				return err
			}
			last := keys[len(keys)-1]
			arr, _ := parent[last].([]any)
			if _, exists := parent[last]; exists && arr == nil {
				return fmt.Errorf("%s is not an array of tables", strings.Join(keys, "."))
			}
			t := map[string]any{}
			parent[last] = append(arr, t)
			cur = t
		case p.peek() == '[':
			p.pos++
			keys, err := p.key()
			if err != nil {
				return err
			}
			p.skipSpace()
			if p.peek() != ']' {
				return fmt.Errorf("expected ] after table name")
			}
			p.pos++
			t, err := walk(root, keys)
			if err != nil {
				return err
			}
			cur = t
		default:
			if err := p.keyValue(cur); err != nil {
				return err
			}
		}
		if err := p.endOfLine(); err != nil {
			return err
		}
	}
}

// walk returns the table at keys, creating tables as needed; a key holding an array of tables
// resolves to its last element.
func walk(t map[string]any, keys []string) (map[string]any, error) {
	for _, k := range keys {
		switch v := t[k].(type) {
		case nil:
			n := map[string]any{}
			t[k] = n
			t = n
		case map[string]any:
			t = v
		case []any:
			if len(v) == 0 {
				return nil, fmt.Errorf("%s is not a table", k)
			}
			last, ok := v[len(v)-1].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s is not a table", k)
			}
			t = last
		default:
			return nil, fmt.Errorf("%s is already a value", k)
		}
	}
	return t, nil
}

func (p *parser) keyValue(t map[string]any) error {
	keys, err := p.key()
	if err != nil {
		return err
	}
	p.skipSpace()
	if p.peek() != '=' {
		return fmt.Errorf("expected = after key %s", strings.Join(keys, "."))
	}
	p.pos++
	p.skipSpace()
	v, err := p.value()
	if err != nil {
		return err
	}
	parent, err := walk(t, keys[:len(keys)-1])
	if err != nil {
		return err
	}
	last := keys[len(keys)-1]
	if _, dup := parent[last]; dup {
		return fmt.Errorf("duplicate key %s", strings.Join(keys, "."))
	}
	parent[last] = v
	return nil
}

// key reads a (possibly dotted, possibly quoted) key.
func (p *parser) key() ([]string, error) {
	var out []string
	for {
		p.skipSpace()
		var k string
		var err error
		switch p.peek() {
		case '"':
			k, err = p.basicString()
		case '\'':
			k, err = p.literalString()
		default:
			start := p.pos
			for !p.eof() {
				c := p.peek()
				if c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
					p.pos++
					continue
				}
				break
			}
			k = p.src[start:p.pos]
			if k == "" {
				return nil, fmt.Errorf("expected a key, found %q", p.peek())
			}
		}
		if err != nil {
			return nil, err
		}
		out = append(out, k)
		p.skipSpace()
		if p.peek() != '.' {
			return out, nil
		}
		p.pos++
	}
}

func (p *parser) value() (any, error) {
	if p.eof() {
		return nil, fmt.Errorf("missing value")
	}
	rest := p.src[p.pos:]
	switch {
	case strings.HasPrefix(rest, `"""`):
		return p.multiBasic()
	case strings.HasPrefix(rest, "'''"):
		return p.multiLiteral()
	case rest[0] == '"':
		return p.basicString()
	case rest[0] == '\'':
		return p.literalString()
	case rest[0] == '[':
		return p.array()
	case rest[0] == '{':
		return p.inlineTable()
	case strings.HasPrefix(rest, "true") && !bareChar(rest, 4):
		p.pos += 4
		return true, nil
	case strings.HasPrefix(rest, "false") && !bareChar(rest, 5):
		p.pos += 5
		return false, nil
	}
	return p.scalar()
}

func bareChar(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	c := s[i]
	return c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// scalar reads a number, date or time.
func (p *parser) scalar() (any, error) {
	start := p.pos
	for !p.eof() {
		c := p.peek()
		if c == ',' || c == ']' || c == '}' || c == '\n' || c == '\r' || c == '#' {
			break
		}
		// A space is allowed once, between a date and a time.
		if c == ' ' || c == '\t' {
			if p.pos+1 < len(p.src) && p.src[p.pos+1] >= '0' && p.src[p.pos+1] <= '9' && strings.Count(p.src[start:p.pos], "-") == 2 && !strings.Contains(p.src[start:p.pos], ":") {
				p.pos++
				continue
			}
			break
		}
		p.pos++
	}
	raw := p.src[start:p.pos]
	if raw == "" {
		return nil, fmt.Errorf("missing value")
	}
	s := strings.ReplaceAll(raw, "_", "")
	switch s {
	case "inf", "+inf", "-inf", "nan", "+nan", "-nan":
		f, _ := strconv.ParseFloat(strings.TrimPrefix(s, "+"), 64)
		return f, nil
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0o") || strings.HasPrefix(s, "0b") {
		if n, err := strconv.ParseInt(s, 0, 64); err == nil {
			return n, nil
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !strings.ContainsAny(s, ":") && strings.Count(s, "-") <= 1+strings.Count(s, "e-")+strings.Count(s, "E-") {
		return f, nil
	}
	if strings.ContainsAny(raw, "-:") && raw[0] >= '0' && raw[0] <= '9' {
		return raw, nil // a date, time or date-time, kept as written
	}
	return nil, fmt.Errorf("invalid value %q", raw)
}

func (p *parser) array() ([]any, error) {
	p.pos++ // [
	out := []any{}
	for {
		p.skipBlank()
		if p.eof() {
			return nil, fmt.Errorf("unterminated array")
		}
		if p.peek() == ']' {
			p.pos++
			return out, nil
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		p.skipBlank()
		switch p.peek() {
		case ',':
			p.pos++
		case ']':
		default:
			return nil, fmt.Errorf("expected , or ] in array")
		}
	}
}

func (p *parser) inlineTable() (map[string]any, error) {
	p.pos++ // {
	out := map[string]any{}
	p.skipSpace()
	if p.peek() == '}' {
		p.pos++
		return out, nil
	}
	for {
		p.skipSpace()
		if err := p.keyValue(out); err != nil {
			return nil, err
		}
		p.skipSpace()
		switch p.peek() {
		case ',':
			p.pos++
		case '}':
			p.pos++
			return out, nil
		default:
			return nil, fmt.Errorf("expected , or } in inline table")
		}
	}
}

func (p *parser) literalString() (string, error) {
	p.pos++ // '
	start := p.pos
	for !p.eof() && p.peek() != '\'' {
		if p.peek() == '\n' {
			return "", fmt.Errorf("newline in string")
		}
		p.pos++
	}
	if p.eof() {
		return "", fmt.Errorf("unterminated string")
	}
	s := p.src[start:p.pos]
	p.pos++
	return s, nil
}

func (p *parser) multiLiteral() (string, error) {
	p.pos += 3
	if strings.HasPrefix(p.src[p.pos:], "\r\n") {
		p.pos += 2
	} else if p.peek() == '\n' {
		p.next()
	}
	end := strings.Index(p.src[p.pos:], "'''")
	if end < 0 {
		return "", fmt.Errorf("unterminated string")
	}
	// Up to two quotes may directly precede the closing delimiter.
	for end+3 < len(p.src[p.pos:]) && p.src[p.pos+end+3] == '\'' && end < len(p.src[p.pos:]) {
		end++
	}
	s := p.src[p.pos : p.pos+end]
	p.line += strings.Count(s, "\n")
	p.pos += end + 3
	return s, nil
}

func (p *parser) basicString() (string, error) {
	p.pos++ // "
	var b strings.Builder
	for {
		if p.eof() {
			return "", fmt.Errorf("unterminated string")
		}
		c := p.peek()
		switch c {
		case '"':
			p.pos++
			return b.String(), nil
		case '\n':
			return "", fmt.Errorf("newline in string")
		case '\\':
			if err := p.escape(&b); err != nil {
				return "", err
			}
		default:
			b.WriteByte(p.next())
		}
	}
}

func (p *parser) multiBasic() (string, error) {
	p.pos += 3
	if strings.HasPrefix(p.src[p.pos:], "\r\n") {
		p.pos += 2
	} else if p.peek() == '\n' {
		p.next()
	}
	var b strings.Builder
	for {
		if p.eof() {
			return "", fmt.Errorf("unterminated string")
		}
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			// Up to two quotes may directly precede the closing delimiter.
			n := 3
			for n < 5 && p.pos+n < len(p.src) && p.src[p.pos+n] == '"' {
				n++
			}
			b.WriteString(strings.Repeat(`"`, n-3))
			p.pos += n
			return b.String(), nil
		}
		c := p.peek()
		if c != '\\' {
			b.WriteByte(p.next())
			continue
		}
		// A backslash at the end of a line trims the newline and following whitespace.
		j := p.pos + 1
		for j < len(p.src) && (p.src[j] == ' ' || p.src[j] == '\t' || p.src[j] == '\r') {
			j++
		}
		if j < len(p.src) && p.src[j] == '\n' {
			p.pos = j
			for !p.eof() && strings.ContainsRune(" \t\r\n", rune(p.peek())) {
				p.next()
			}
			continue
		}
		if err := p.escape(&b); err != nil {
			return "", err
		}
	}
}

func (p *parser) escape(b *strings.Builder) error {
	p.pos++ // backslash
	if p.eof() {
		return fmt.Errorf("unterminated escape")
	}
	c := p.next()
	switch c {
	case 'b':
		b.WriteByte('\b')
	case 't':
		b.WriteByte('\t')
	case 'n':
		b.WriteByte('\n')
	case 'f':
		b.WriteByte('\f')
	case 'r':
		b.WriteByte('\r')
	case 'e':
		b.WriteByte(0x1b)
	case '"':
		b.WriteByte('"')
	case '\\':
		b.WriteByte('\\')
	case 'u', 'U':
		n := 4
		if c == 'U' {
			n = 8
		}
		if p.pos+n > len(p.src) {
			return fmt.Errorf("short unicode escape")
		}
		r, err := strconv.ParseUint(p.src[p.pos:p.pos+n], 16, 32)
		if err != nil || !utf8.ValidRune(rune(r)) {
			return fmt.Errorf("invalid unicode escape")
		}
		b.WriteRune(rune(r))
		p.pos += n
	default:
		return fmt.Errorf("invalid escape \\%c", c)
	}
	return nil
}

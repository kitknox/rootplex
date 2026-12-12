package terminal

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrNotFound = errors.New("terminal data expired or missing")
var ErrTooLarge = errors.New("output too large, use max_bytes to paginate")

type blob struct {
	id      int
	text    string
	expires time.Time
}

type blobStore struct {
	items []blob
	id    int
}

func (b *blobStore) save(text string, lifetime time.Duration) int {
	b.id++
	b.items = append(b.items, blob{b.id, text, time.Now().Add(lifetime)})
	total := 0
	for i := len(b.items) - 1; i >= 0; i-- {
		total += len(b.items[i].text)
		if i < len(b.items)-1 && (total > 16<<20 || len(b.items)-i > 4 || time.Now().After(b.items[i].expires)) {
			clear(b.items[:i+1])
			b.items = b.items[i+1:]
			break
		}
	}
	return b.id
}

// Count bytes after encoding/json escapes the string. Always stop on a
// UTF-8 boundary, even when the next character expands into a JSON escape.
func chunk(text string, limit int) string {
	for i, c := range text {
		switch c {
		case '\b', '\f', '\r', '\n', '\t', '"', '\\':
			limit -= 2
		case '<', '>', '&', '\u2028', '\u2029':
			limit -= 6
		default:
			if c < 32 {
				limit -= 6
			} else if c == utf8.RuneError && !utf8.RuneStart(text[i]) {
				// A byte offset may point at a continuation byte. Count
				// the original byte before replacing it for JSON output.
				limit--
			} else {
				limit -= utf8.RuneLen(c)
			}
		}
		if limit < 0 {
			if i == 0 {
				// A page must make progress even when a single character
				// or its JSON escape exceeds the requested byte budget.
				_, i = utf8.DecodeRuneInString(text)
			}
			return text[:i]
		}
	}
	return text
}

func (b *blobStore) formatted(text string, limit int) (object, error) {
	if limit < 0 {
		return nil, errors.New("max_bytes cannot be negative")
	}
	text = strings.ToValidUTF8(text, "\ufffd")
	if limit == 0 {
		if p := chunk(text, 960<<10); len(p) < len(text) {
			return nil, ErrTooLarge
		}
		return object{"content": text}, nil
	}
	part := chunk(text, min(limit, 960<<10))
	m := object{"content": part}
	if text != "" {
		m["total"] = len(text)
	}
	if len(part) < len(text) {
		m["id"] = b.save(text, 5*time.Minute)
	} else {
		m["eof"] = true
	}
	return m, nil
}

func (b *blobStore) read(m object) (object, error) {
	id, off, limit := num(m["id"]), num(m["offset"]), num(m["max_bytes"])
	if id == 0 {
		id = b.id
	}
	if limit == 0 {
		limit = 48 << 10
	}
	if limit < 0 || off < 0 {
		return nil, errors.New("negative offset or max_bytes")
	}
	for _, v := range b.items {
		if v.id != id || time.Now().After(v.expires) {
			continue
		}
		off = min(off, len(v.text))
		part := chunk(v.text[off:], min(limit, 960<<10))
		eof := off+len(part) == len(v.text)
		if len(part) > 0 && !utf8.RuneStart(part[0]) {
			part = string([]rune(part))
		}
		return object{"id": id, "data": part, "eof": eof, "total": len(v.text)}, nil
	}
	return nil, ErrNotFound
}

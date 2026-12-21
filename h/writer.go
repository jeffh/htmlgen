// Package h provides streaming, imperative HTML generation.
package h

import (
	"bytes"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"strings"
)

// flushThreshold is the buffered byte count that triggers a write to the
// underlying io.Writer.
const flushThreshold = 4 << 10

const (
	spaces64 = "                                                                "
	tabs32   = "\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t\t"
)

// escapeFlag marks the six bytes that require HTML escaping.
var escapeFlag = [256]uint8{
	'\x00': 1,
	'"':    1,
	'\'':   1,
	'&':    1,
	'<':    1,
	'>':    1,
}

// B is a streaming HTML builder bound to an io.Writer. It tracks open tags,
// optional pretty-printing, and a sticky write error. Output accumulates in an
// internal buffer and is written to the io.Writer in chunks. A B is not safe
// for concurrent use by multiple goroutines; each Render gets its own B.
type B struct {
	// Hot fields grouped into the first cache line.
	buf      []byte
	err      error
	indent   string
	openTags []string

	w               io.Writer
	scratch         []byte
	indentCacheUnit string
	indentBuf       []byte
	atLineStart     bool
	maxLineLen      int
	strBuf          strings.Builder
	byteBuf         bytes.Buffer
}

// Err returns the first write error encountered, if any. Because output is
// buffered, Err reflects only the errors observed as of the last flush; a
// failing writer may not surface until the buffer fills or Flush is called. In
// a long streaming loop, call Flush at loop boundaries to observe write errors
// promptly. Render and RenderIndent flush before returning, so their return
// value always reports the write error.
func (b *B) Err() error {
	return b.err
}

// Flush writes any buffered output to the underlying io.Writer and returns the
// sticky error. Render and RenderIndent flush on completion; call Flush
// explicitly when bytes must reach the client mid-render, as with server-sent
// events or a long streaming response. After a failed flush all further output
// is discarded.
//
// A B is valid only for the duration of the Render call that created it, since
// it is returned to a pool afterwards. Do not retain it, and do not call Flush
// once that Render has returned.
func (b *B) Flush() error {
	if b.err != nil || len(b.buf) == 0 {
		return b.err
	}
	_, err := b.w.Write(b.buf)
	b.buf = b.buf[:0]
	b.setErr(err)
	return b.err
}

// SetMaxLineLength sets the maximum line length before attributes wrap onto
// new lines when pretty-printing. 0 (the default) disables wrapping. Call it
// at the top of a RenderIndent body; it has no visible effect without
// indentation.
func (b *B) SetMaxLineLength(maxLen int) {
	b.maxLineLen = maxLen
}

func (b *B) setErr(err error) {
	if b.err == nil && err != nil {
		b.err = err
	}
}

func (b *B) maybeFlush() {
	if len(b.buf) >= flushThreshold {
		b.Flush()
	}
}

func (b *B) writeString(value string) {
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, value...)
	b.maybeFlush()
}

func (b *B) writeEscaped(value string) {
	if b.err != nil {
		return
	}
	if len(value) >= flushThreshold {
		b.writeEscapedLarge(value)
		return
	}
	b.buf = appendEscaped(b.buf, value)
	b.maybeFlush()
}

// writeEscapedLarge escapes value a chunk of input at a time, writing each
// chunk straight through, so a multi-megabyte value costs a bounded amount of
// memory instead of an escaped copy of the whole input. scratch holds one
// escaped chunk, at most 5x the chunk size because that is the longest
// replacement.
func (b *B) writeEscapedLarge(value string) {
	if b.Flush() != nil {
		return
	}
	for len(value) > 0 {
		chunk := value
		if len(chunk) > flushThreshold {
			chunk = chunk[:flushThreshold]
		}
		value = value[len(chunk):]
		b.scratch = appendEscaped(b.scratch[:0], chunk)
		if _, err := b.w.Write(b.scratch); err != nil {
			b.setErr(err)
			return
		}
	}
}

func (b *B) writeEscapedLargeBytes(value []byte) {
	if b.Flush() != nil {
		return
	}
	for len(value) > 0 {
		chunk := value
		if len(chunk) > flushThreshold {
			chunk = chunk[:flushThreshold]
		}
		value = value[len(chunk):]
		b.scratch = appendEscapedBytes(b.scratch[:0], chunk)
		if _, err := b.w.Write(b.scratch); err != nil {
			b.setErr(err)
			return
		}
	}
}

func (b *B) writeBytesDirect(value []byte) error {
	for len(value) > 0 {
		chunk := value
		if len(chunk) > flushThreshold {
			chunk = chunk[:flushThreshold]
		}
		if _, err := b.w.Write(chunk); err != nil {
			return err
		}
		value = value[len(chunk):]
	}
	return nil
}

// needsEscape64 tests 8 bytes in parallel for any of '\x00', '"', '&', '\”,
// '<', '>'. It returns a non-zero mask whose lowest set bit identifies the
// first matching byte (offset = bits.TrailingZeros64(m) >> 3).
//
// '&' (0x26) and '\” (0x27) differ only in bit 0; '<' (0x3c) and '>' (0x3e)
// differ only in bit 1. Clearing those bits lets four Mycroft zero-byte tests
// cover all six characters with zero false positives.
func needsEscape64(w uint64) uint64 {
	const (
		lo = 0x0101010101010101
		hi = 0x8080808080808080
	)
	x0 := w
	x1 := w ^ 0x2222222222222222
	x2 := (x1 &^ 0x0101010101010101) ^ 0x0404040404040404
	x3 := (w &^ 0x0202020202020202) ^ 0x3c3c3c3c3c3c3c3c
	return (((x0 - lo) &^ x0) | ((x1 - lo) &^ x1) | ((x2 - lo) &^ x2) | ((x3 - lo) &^ x3)) & hi
}

// appendShort appends s to dst without calling runtime.memmove for 4..8 byte
// strings (most HTML tags, attribute names, and short values) when spare
// capacity is available.
func appendShort(dst []byte, s string) []byte {
	n := len(s)
	l := len(dst)
	if n >= 4 && n <= 8 && l+n <= cap(dst) {
		out := dst[l : l+n]
		copy(out[:4], s[:4])
		copy(out[n-4:], s[n-4:])
		return dst[:l+n]
	}
	return append(dst, s...)
}

// appendEscaped appends value to dst with HTML special bytes escaped. The fast
// path scans 8 bytes at a time without mutating dst so plain text (the common
// case) incurs only a single append.
func appendEscaped(dst []byte, value string) []byte {
	s := value
	for len(s) >= 8 {
		_ = s[7]
		w := uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
			uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
		if m := needsEscape64(w); m != 0 {
			return appendEscapedSlow(dst, value, len(value)-len(s)+bits.TrailingZeros64(m)>>3)
		}
		s = s[8:]
	}
	for i := 0; i < len(s); i++ {
		if escapeFlag[s[i]] != 0 {
			return appendEscapedSlow(dst, value, len(value)-len(s)+i)
		}
	}
	return appendShort(dst, value)
}

func appendEscapedSlow(dst []byte, value string, start int) []byte {
	rem := len(value) - start
	need := start + rem*5
	if cap(dst)-len(dst) < need {
		if rem > 256 {
			return appendEscapedFallback(dst, value, start)
		}
		dst = slices.Grow(dst, need)
	}
	out := dst[len(dst) : len(dst)+need]
	pos := 0
	if start > 0 {
		pos = copy(out, value[:start])
	}
	for i := start; i < len(value); i++ {
		c := value[i]
		if escapeFlag[c] == 0 {
			out[pos] = c
			pos++
			continue
		}
		switch c {
		case '"':
			out[pos], out[pos+1], out[pos+2], out[pos+3], out[pos+4] = '&', '#', '3', '4', ';'
			pos += 5
		case '\'':
			out[pos], out[pos+1], out[pos+2], out[pos+3], out[pos+4] = '&', '#', '3', '9', ';'
			pos += 5
		case '&':
			out[pos], out[pos+1], out[pos+2], out[pos+3], out[pos+4] = '&', 'a', 'm', 'p', ';'
			pos += 5
		case '<':
			out[pos], out[pos+1], out[pos+2], out[pos+3] = '&', 'l', 't', ';'
			pos += 4
		case '>':
			out[pos], out[pos+1], out[pos+2], out[pos+3] = '&', 'g', 't', ';'
			pos += 4
		default: // '\x00' -> U+FFFD (EF BF BD)
			out[pos], out[pos+1], out[pos+2] = 0xef, 0xbf, 0xbd
			pos += 3
		}
	}
	return dst[:len(dst)+pos]
}

func appendEscapeSeq(dst []byte, c byte) []byte {
	switch c {
	case '"':
		return append(dst, "&#34;"...)
	case '\'':
		return append(dst, "&#39;"...)
	case '&':
		return append(dst, "&amp;"...)
	case '<':
		return append(dst, "&lt;"...)
	case '>':
		return append(dst, "&gt;"...)
	default: // '\x00'
		return append(dst, "\uFFFD"...)
	}
}

func appendEscapedFallback(dst []byte, value string, start int) []byte {
	last := 0
	for i := start; i < len(value); i++ {
		c := value[i]
		if escapeFlag[c] == 0 {
			continue
		}
		if i > last {
			dst = append(dst, value[last:i]...)
		}
		dst = appendEscapeSeq(dst, c)
		last = i + 1
	}
	if last < len(value) {
		dst = append(dst, value[last:]...)
	}
	return dst
}

func appendEscapedBytes(dst, value []byte) []byte {
	s := value
	for len(s) >= 8 {
		_ = s[7]
		w := uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
			uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
		if m := needsEscape64(w); m != 0 {
			return appendEscapedBytesSlow(dst, value, len(value)-len(s)+bits.TrailingZeros64(m)>>3)
		}
		s = s[8:]
	}
	for i := 0; i < len(s); i++ {
		if escapeFlag[s[i]] != 0 {
			return appendEscapedBytesSlow(dst, value, len(value)-len(s)+i)
		}
	}
	return append(dst, value...)
}

func appendEscapedBytesSlow(dst, value []byte, start int) []byte {
	last := 0
	for i := start; i < len(value); i++ {
		c := value[i]
		if escapeFlag[c] == 0 {
			continue
		}
		if i > last {
			dst = append(dst, value[last:i]...)
		}
		dst = appendEscapeSeq(dst, c)
		last = i + 1
	}
	if last < len(value) {
		dst = append(dst, value[last:]...)
	}
	return dst
}

func (b *B) appendIndent(depth int) {
	if depth <= 0 {
		return
	}
	n := depth * len(b.indent)
	switch b.indent {
	case "  ", "    ", " ":
		if n <= len(spaces64) {
			b.buf = append(b.buf, spaces64[:n]...)
			return
		}
	case "\t":
		if n <= len(tabs32) {
			b.buf = append(b.buf, tabs32[:n]...)
			return
		}
	}
	if b.indentCacheUnit != b.indent {
		b.indentCacheUnit = b.indent
		b.indentBuf = b.indentBuf[:0]
	}
	for len(b.indentBuf) < n {
		b.indentBuf = append(b.indentBuf, b.indent...)
	}
	b.buf = append(b.buf, b.indentBuf[:n]...)
}

func (b *B) writeIndentNewline() {
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err == nil {
		b.atLineStart = true
	}
}

func (b *B) writeIndent(modifier int) {
	if b.err != nil {
		return
	}
	depth := len(b.openTags) + modifier
	if depth <= 0 {
		return
	}
	b.appendIndent(depth)
	b.maybeFlush()
	if b.err == nil {
		b.atLineStart = false
	}
}

func attrLen(attr Attribute) int {
	if attr.Value == "" {
		return 1 + len(attr.Name)
	}
	return 1 + len(attr.Name) + 2 + len(attr.Value) + 1
}

// writeAttrsCompact appends attributes in non-indenting mode, keeping the
// buffer slice header in registers across the loop.
func (b *B) writeAttrsCompact(attrs Attributes) {
	buf := b.buf
	for _, attr := range attrs {
		if attr.Name == "" {
			continue
		}
		buf = append(buf, ' ')
		buf = appendShort(buf, attr.Name)
		if attr.Value != "" {
			buf = append(buf, '=', '"')
			if len(attr.Value) >= flushThreshold {
				b.buf = buf
				b.writeEscapedLarge(attr.Value)
				if b.err != nil {
					return
				}
				buf = b.buf
			} else {
				buf = appendEscaped(buf, attr.Value)
			}
			buf = append(buf, '"')
		}
		if len(buf) >= flushThreshold {
			b.buf = buf
			if b.Flush() != nil {
				return
			}
			buf = b.buf
		}
	}
	b.buf = buf
}

func (b *B) writeAttrsIndent(attrs Attributes, lineLen int) {
	for _, attr := range attrs {
		if b.err != nil {
			return
		}
		if attr.Name == "" {
			continue
		}

		length := attrLen(attr)
		wrapped := false
		if b.maxLineLen > 0 && lineLen+length > b.maxLineLen {
			b.buf = append(b.buf, '\n')
			b.maybeFlush()
			if b.err != nil {
				return
			}
			depth := len(b.openTags) + 1
			b.appendIndent(depth)
			b.maybeFlush()
			if b.err != nil {
				return
			}
			lineLen = depth * len(b.indent)
			wrapped = true
		}

		if !wrapped {
			b.buf = append(b.buf, ' ')
		}
		b.buf = append(b.buf, attr.Name...)
		if attr.Value != "" {
			b.buf = append(b.buf, '=', '"')
			if len(attr.Value) >= flushThreshold {
				b.writeEscapedLarge(attr.Value)
				if b.err != nil {
					return
				}
			} else {
				b.buf = appendEscaped(b.buf, attr.Value)
			}
			b.buf = append(b.buf, '"')
		}
		b.maybeFlush()
		if wrapped {
			lineLen += length - 1
		} else {
			lineLen += length
		}
	}
}

// openTag writes an opening tag and pushes close onto the open-tag stack. open
// is the tag's literal prefix ("<div") and close its literal end tag
// ("</div>"). Used for defensive closing via closeAll.
func (b *B) openTag(open, close string, attrs Attributes) {
	if b.err != nil {
		return
	}
	if b.indent != "" {
		depth := len(b.openTags)
		lineLen := len(open) + depth*len(b.indent)
		b.writeIndent(0)
		b.buf = append(b.buf, open...)
		if len(attrs) > 0 {
			b.writeAttrsIndent(attrs, lineLen)
			if b.err != nil {
				return
			}
		}
		b.buf = append(b.buf, '>')
		b.maybeFlush()
		b.writeIndentNewline()
	} else {
		b.buf = append(b.buf, open...)
		if len(attrs) > 0 {
			b.writeAttrsCompact(attrs)
			if b.err != nil {
				return
			}
		}
		b.buf = append(b.buf, '>')
		b.maybeFlush()
	}
	if b.err == nil {
		b.openTags = append(b.openTags, close)
	}
}

func (b *B) appendCloseTag(tag string) {
	if len(tag) > 0 && tag[0] == '<' {
		b.buf = appendShort(b.buf, tag)
		return
	}
	b.buf = append(b.buf, '<', '/')
	b.buf = append(b.buf, tag...)
	b.buf = append(b.buf, '>')
}

func (b *B) closeOneTag() {
	if b.err != nil {
		return
	}
	size := len(b.openTags)
	if size == 0 {
		return
	}
	tag := b.openTags[size-1]
	if b.indent != "" {
		if !b.atLineStart {
			b.writeIndentNewline()
			if b.err != nil {
				return
			}
		}
		b.writeIndent(-1)
		b.appendCloseTag(tag)
		b.maybeFlush()
		b.writeIndentNewline()
	} else {
		b.appendCloseTag(tag)
		b.maybeFlush()
	}
	if b.err == nil {
		b.openTags[size-1] = ""
		b.openTags = b.openTags[:size-1]
	}
}

func (b *B) closeAll() {
	for b.err == nil && len(b.openTags) > 0 {
		b.closeOneTag()
	}
}

// element writes a container element. open is the complete opening tag without
// attributes (e.g. "<div>") and close is the closing tag (e.g. "</div>").
// attrs and body arrive with concrete types, so no argument is boxed and a
// capturing body closure stays on the stack.
func (b *B) element(open, close string, attrs Attributes, body Body) {
	if b.err != nil {
		return
	}
	if b.indent != "" {
		b.elementIndent(open, close, attrs, body)
		return
	}
	if len(attrs) == 0 {
		b.buf = appendShort(b.buf, open)
	} else {
		b.buf = appendShort(b.buf, open[:len(open)-1])
		b.writeAttrsCompact(attrs)
		if b.err != nil {
			return
		}
		b.buf = append(b.buf, '>')
	}
	if len(b.buf) >= flushThreshold {
		if b.Flush() != nil {
			return
		}
	}
	if body != nil {
		mark := len(b.openTags)
		b.openTags = append(b.openTags, close)
		body(b)
		if b.err != nil {
			return
		}
		if len(b.openTags) != mark+1 {
			b.closeOneTag()
			return
		}
		b.openTags = b.openTags[:mark]
	}
	b.buf = appendShort(b.buf, close)
	if len(b.buf) >= flushThreshold {
		b.Flush()
	}
}

func (b *B) elementIndent(open, close string, attrs Attributes, body Body) {
	depth := len(b.openTags)
	if depth > 0 {
		b.appendIndent(depth)
		b.maybeFlush()
		if b.err != nil {
			return
		}
		b.atLineStart = false
	}
	if len(attrs) == 0 {
		b.buf = append(b.buf, open...)
	} else {
		prefix := open[:len(open)-1]
		lineLen := len(prefix) + depth*len(b.indent)
		b.buf = append(b.buf, prefix...)
		b.writeAttrsIndent(attrs, lineLen)
		if b.err != nil {
			return
		}
		b.buf = append(b.buf, '>')
	}
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.atLineStart = true
	if body != nil {
		mark := len(b.openTags)
		b.openTags = append(b.openTags, close)
		body(b)
		if b.err != nil {
			return
		}
		if len(b.openTags) != mark+1 {
			b.closeOneTag()
			return
		}
		b.openTags = b.openTags[:mark]
	}
	if !b.atLineStart {
		b.buf = append(b.buf, '\n')
		b.maybeFlush()
		if b.err != nil {
			return
		}
		b.atLineStart = true
	}
	if depth := len(b.openTags); depth > 0 {
		b.appendIndent(depth)
		b.maybeFlush()
		if b.err != nil {
			return
		}
	}
	b.buf = append(b.buf, close...)
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err == nil {
		b.atLineStart = true
	}
}

// voidTag writes a self-closing element. open is the complete void tag without
// attributes (e.g. "<img/>").
func (b *B) voidTag(open string, attrs Attributes) {
	if b.err != nil {
		return
	}
	if b.indent != "" {
		b.voidTagIndent(open, attrs)
		return
	}
	if len(attrs) == 0 {
		b.buf = appendShort(b.buf, open)
	} else {
		b.buf = appendShort(b.buf, open[:len(open)-2])
		b.writeAttrsCompact(attrs)
		if b.err != nil {
			return
		}
		b.buf = append(b.buf, '/', '>')
	}
	if len(b.buf) >= flushThreshold {
		b.Flush()
	}
}

func (b *B) voidTagIndent(open string, attrs Attributes) {
	depth := len(b.openTags)
	if depth > 0 {
		b.appendIndent(depth)
		b.maybeFlush()
		if b.err != nil {
			return
		}
		b.atLineStart = false
	}
	if len(attrs) == 0 {
		b.buf = append(b.buf, open...)
	} else {
		prefix := open[:len(open)-2]
		lineLen := len(prefix) + depth*len(b.indent)
		b.buf = append(b.buf, prefix...)
		b.writeAttrsIndent(attrs, lineLen)
		if b.err != nil {
			return
		}
		b.buf = append(b.buf, '/', '>')
	}
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err == nil {
		b.atLineStart = true
	}
}

// Doctype writes the HTML5 doctype declaration.
func (b *B) Doctype() {
	b.writeString("<!DOCTYPE html>\n")
}

// Text writes HTML-escaped text.
func (b *B) Text(value string) {
	if b.err != nil {
		return
	}
	if b.indent != "" {
		b.textIndent(value)
		return
	}
	if len(value) >= flushThreshold {
		b.writeEscapedLarge(value)
		return
	}
	b.buf = appendEscaped(b.buf, value)
	if len(b.buf) >= flushThreshold {
		b.Flush()
	}
}

func (b *B) textIndent(value string) {
	if b.atLineStart {
		if depth := len(b.openTags); depth > 0 {
			b.appendIndent(depth)
			b.maybeFlush()
			if b.err != nil {
				return
			}
			b.atLineStart = false
		}
	}
	b.writeEscaped(value)
	if b.err == nil {
		b.buf = append(b.buf, '\n')
		b.maybeFlush()
		if b.err == nil {
			b.atLineStart = true
		}
	}
}

// Textf writes HTML-escaped formatted text.
func (b *B) Textf(format string, args ...any) {
	if b.err != nil {
		return
	}
	// Detach b.scratch during formatting so a fmt.Stringer callback that writes
	// to b re-entrantly cannot alias or overwrite the formatted bytes.
	buf := b.scratch[:0]
	b.scratch = nil
	buf = fmt.Appendf(buf, format, args...)
	if b.err == nil {
		if b.indent != "" && b.atLineStart {
			if depth := len(b.openTags); depth > 0 {
				b.appendIndent(depth)
				b.maybeFlush()
				if b.err == nil {
					b.atLineStart = false
				}
			}
		}
		if b.err == nil {
			if len(buf) >= flushThreshold {
				b.writeEscapedLargeBytes(buf)
			} else {
				b.buf = appendEscapedBytes(b.buf, buf)
				b.maybeFlush()
			}
			if b.indent != "" && b.err == nil {
				b.buf = append(b.buf, '\n')
				b.maybeFlush()
				if b.err == nil {
					b.atLineStart = true
				}
			}
		}
	}
	if cap(buf) <= maxPooledBuffer && cap(buf) > cap(b.scratch) {
		b.scratch = buf[:0]
	}
}

// Raw writes unescaped HTML. The caller must ensure value is safe.
func (b *B) Raw(value string) {
	if b.err != nil {
		return
	}
	if len(value) >= flushThreshold {
		// Written straight through so one large value cannot inflate the
		// pooled buffer past its working size.
		if b.Flush() == nil {
			b.setErr(b.writeStringDirect(value))
		}
	} else {
		b.buf = append(b.buf, value...)
		if len(b.buf) >= flushThreshold {
			b.Flush()
		}
	}
	if b.indent != "" && b.err == nil && value != "" {
		b.atLineStart = value[len(value)-1] == '\n'
	}
}

// writeStringDirect writes value straight to the underlying writer, bypassing
// the buffer. When w lacks io.StringWriter, the []byte conversion happens one
// scratch-sized chunk at a time so a multi-megabyte value never allocates a
// full copy.
func (b *B) writeStringDirect(value string) error {
	if sw, ok := b.w.(io.StringWriter); ok {
		_, err := sw.WriteString(value)
		return err
	}
	for len(value) > 0 {
		chunk := value
		if len(chunk) > flushThreshold {
			chunk = chunk[:flushThreshold]
		}
		b.scratch = append(b.scratch[:0], chunk...)
		if _, err := b.w.Write(b.scratch); err != nil {
			return err
		}
		value = value[len(chunk):]
	}
	return nil
}

// Rawf writes unescaped formatted HTML. The caller must ensure the result is safe.
func (b *B) Rawf(format string, args ...any) {
	if b.err != nil {
		return
	}
	// Detach b.scratch during formatting so a fmt.Stringer callback that writes
	// to b re-entrantly cannot alias or overwrite the formatted bytes.
	buf := b.scratch[:0]
	b.scratch = nil
	buf = fmt.Appendf(buf, format, args...)
	if b.err == nil {
		if len(buf) >= flushThreshold {
			if b.Flush() == nil {
				if sw, ok := b.w.(io.StringWriter); ok {
					_, err := sw.WriteString(string(buf))
					b.setErr(err)
				} else {
					b.setErr(b.writeBytesDirect(buf))
				}
			}
		} else {
			b.buf = append(b.buf, buf...)
			b.maybeFlush()
		}
		if b.indent != "" && b.err == nil && len(buf) > 0 {
			b.atLineStart = buf[len(buf)-1] == '\n'
		}
	}
	if cap(buf) <= maxPooledBuffer && cap(buf) > cap(b.scratch) {
		b.scratch = buf[:0]
	}
}

// El writes an arbitrary container element.
// Panics if name is not an ASCII letter followed by ASCII letters, digits,
// '_', '.', ':', or '-'; tag names must never come from untrusted input.
func (b *B) El(name string, attrs Attributes, body Body) {
	validateTagName(name)
	if b.err != nil {
		return
	}
	if b.indent != "" {
		b.elIndent(name, attrs, body)
		return
	}
	b.buf = append(b.buf, '<')
	b.buf = append(b.buf, name...)
	if len(attrs) > 0 {
		b.writeAttrsCompact(attrs)
		if b.err != nil {
			return
		}
	}
	b.buf = append(b.buf, '>')
	if len(b.buf) >= flushThreshold {
		if b.Flush() != nil {
			return
		}
	}
	if body != nil {
		mark := len(b.openTags)
		b.openTags = append(b.openTags, name)
		body(b)
		if b.err != nil {
			return
		}
		if len(b.openTags) != mark+1 {
			b.closeOneTag()
			return
		}
		b.openTags[mark] = ""
		b.openTags = b.openTags[:mark]
	}
	b.buf = append(b.buf, '<', '/')
	b.buf = append(b.buf, name...)
	b.buf = append(b.buf, '>')
	if len(b.buf) >= flushThreshold {
		b.Flush()
	}
}

func (b *B) elIndent(name string, attrs Attributes, body Body) {
	depth := len(b.openTags)
	if depth > 0 {
		b.appendIndent(depth)
		b.maybeFlush()
		if b.err != nil {
			return
		}
		b.atLineStart = false
	}
	b.buf = append(b.buf, '<')
	b.buf = append(b.buf, name...)
	if len(attrs) > 0 {
		lineLen := 1 + len(name) + depth*len(b.indent)
		b.writeAttrsIndent(attrs, lineLen)
		if b.err != nil {
			return
		}
	}
	b.buf = append(b.buf, '>')
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.atLineStart = true
	if body != nil {
		mark := len(b.openTags)
		b.openTags = append(b.openTags, name)
		body(b)
		if b.err != nil {
			return
		}
		if len(b.openTags) != mark+1 {
			b.closeOneTag()
			return
		}
		b.openTags[mark] = ""
		b.openTags = b.openTags[:mark]
	}
	if !b.atLineStart {
		b.buf = append(b.buf, '\n')
		b.maybeFlush()
		if b.err != nil {
			return
		}
		b.atLineStart = true
	}
	if depth := len(b.openTags); depth > 0 {
		b.appendIndent(depth)
		b.maybeFlush()
		if b.err != nil {
			return
		}
	}
	b.buf = append(b.buf, '<', '/')
	b.buf = append(b.buf, name...)
	b.buf = append(b.buf, '>')
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err == nil {
		b.atLineStart = true
	}
}

// VoidEl writes an arbitrary self-closing element.
// Panics if name is not a valid element name (see El).
func (b *B) VoidEl(name string, attrs Attributes) {
	validateTagName(name)
	if b.err != nil {
		return
	}
	if b.indent != "" {
		b.voidElIndent(name, attrs)
		return
	}
	b.buf = append(b.buf, '<')
	b.buf = append(b.buf, name...)
	if len(attrs) > 0 {
		b.writeAttrsCompact(attrs)
		if b.err != nil {
			return
		}
	}
	b.buf = append(b.buf, '/', '>')
	if len(b.buf) >= flushThreshold {
		b.Flush()
	}
}

func (b *B) voidElIndent(name string, attrs Attributes) {
	depth := len(b.openTags)
	if depth > 0 {
		b.appendIndent(depth)
		b.maybeFlush()
		if b.err != nil {
			return
		}
		b.atLineStart = false
	}
	b.buf = append(b.buf, '<')
	b.buf = append(b.buf, name...)
	if len(attrs) > 0 {
		lineLen := 1 + len(name) + depth*len(b.indent)
		b.writeAttrsIndent(attrs, lineLen)
		if b.err != nil {
			return
		}
	}
	b.buf = append(b.buf, '/', '>')
	b.maybeFlush()
	if b.err != nil {
		return
	}
	b.buf = append(b.buf, '\n')
	b.maybeFlush()
	if b.err == nil {
		b.atLineStart = true
	}
}

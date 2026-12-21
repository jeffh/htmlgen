package js

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"unicode/utf8"
)

// writeJSONString writes a JSON-encoded string directly to the buffer,
// avoiding the allocation from json.Marshal.
func writeJSONString(sb *jsBuf, s string) {
	sb.WriteByte('"')
	i := 0
	for i < len(s) {
		c := s[i]
		if c < 0x20 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' || c >= 0x80 {
			break
		}
		i++
	}
	if i == len(s) {
		sb.WriteString(s)
		sb.WriteByte('"')
		return
	}
	if i > 0 {
		sb.WriteString(s[:i])
	}
	writeJSONStringSlow(sb, s[i:])
	sb.WriteByte('"')
}

func writeJSONStringSlow(sb *jsBuf, s string) {
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			switch b {
			case '"':
				sb.WriteString(`\"`)
			case '\\':
				sb.WriteString(`\\`)
			case '\n':
				sb.WriteString(`\n`)
			case '\r':
				sb.WriteString(`\r`)
			case '\t':
				sb.WriteString(`\t`)
			case '\b':
				sb.WriteString(`\b`)
			case '\f':
				sb.WriteString(`\f`)
			case '<':
				// Match json.Marshal HTML-safe escaping
				sb.WriteString("\\u003c")
			case '>':
				sb.WriteString("\\u003e")
			case '&':
				sb.WriteString("\\u0026")
			default:
				if b < 0x20 {
					sb.WriteString(`\u00`)
					sb.WriteByte("0123456789abcdef"[b>>4])
					sb.WriteByte("0123456789abcdef"[b&0xf])
				} else {
					sb.WriteByte(b)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\u2028':
			sb.WriteString("\\u2028")
		case '\u2029':
			sb.WriteString("\\u2029")
		default:
			if r == utf8.RuneError && size == 1 {
				sb.WriteString("\\ufffd")
			} else {
				sb.WriteString(s[i : i+size])
			}
		}
		i += size
	}
}

// literal represents a JavaScript literal value emitted verbatim.
type literal struct {
	value string
}

func (l literal) js(sb *jsBuf) { sb.WriteString(l.value) }

// stringLiteralNode represents a JavaScript string literal that escapes on output.
type stringLiteralNode struct {
	value string
}

func (s stringLiteralNode) js(sb *jsBuf) { writeJSONString(sb, s.value) }

type intNode int64

func (n intNode) js(sb *jsBuf) { *sb = strconv.AppendInt(*sb, int64(n), 10) }

// nanBits is the canonical IEEE-754 bit pattern used for all NaN values so
// js.Float(math.NaN()) compares equal to itself when used as a map key.
var nanBits = math.Float64bits(math.NaN())

// floatNode stores a float64 by its IEEE-754 bit pattern so -0 and +0 remain
// distinct keys and NaN compares equal to itself, matching the previous
// string-backed literal semantics.
type floatNode uint64

func (f floatNode) js(sb *jsBuf) {
	v := math.Float64frombits(uint64(f))
	if math.IsInf(v, 1) {
		sb.WriteString("Infinity")
		return
	}
	if math.IsInf(v, -1) {
		sb.WriteString("-Infinity")
		return
	}
	*sb = strconv.AppendFloat(*sb, v, 'f', -1, 64)
}

// String creates a JavaScript string literal, properly escaped using JSON encoding.
func String(s string) Expr { return Expr{node: stringLiteralNode{s}} }

// Int creates a JavaScript number literal from an integer.
func Int(n int) Expr { return Expr{node: intNode(n)} }

// Int64 creates a JavaScript number literal from an int64.
func Int64(n int64) Expr { return Expr{node: intNode(n)} }

// Float creates a JavaScript number literal from a float64.
//
// Finite values use strconv.FormatFloat with format 'f' and precision -1.
// NaN emits NaN (the same bytes FormatFloat produces). +Inf and -Inf emit
// the JavaScript globals Infinity and -Infinity, which are valid in both
// script and HTML event-handler attributes. The leading '-' on -Infinity
// is written like other negative literals such as -2.5. Float never panics.
func Float(f float64) Expr {
	if math.IsNaN(f) {
		return Expr{node: floatNode(nanBits)}
	}
	return Expr{node: floatNode(math.Float64bits(f))}
}

// Bool creates a JavaScript boolean literal.
func Bool(b bool) Expr {
	if b {
		return Expr{node: literal{"true"}}
	}
	return Expr{node: literal{"false"}}
}

// Null creates a JavaScript null literal.
func Null() Expr { return Expr{node: literal{"null"}} }

// Undefined creates a JavaScript undefined literal.
func Undefined() Expr { return Expr{node: literal{"undefined"}} }

// JSON creates a JavaScript value from a Go value using JSON encoding.
// Panics if the value cannot be marshaled to JSON.
func JSON(value any) Expr {
	b, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Errorf("js.JSON: %w: value=%#v", err, value))
	}
	return Expr{node: literal{string(b)}}
}

// arrayLiteral represents a JavaScript array literal.
type arrayLiteral struct {
	elements []Expr
}

func (a arrayLiteral) js(sb *jsBuf) {
	sb.WriteString("[")
	for i, el := range a.elements {
		if i > 0 {
			sb.WriteString(", ")
		}
		el.js(sb)
	}
	sb.WriteString("]")
}

// Array creates a JavaScript array literal from expressions.
func Array(elements ...Expr) Expr { return Expr{node: arrayLiteral{elements}} }

// KV represents a key-value pair for object literals.
type KV struct {
	Key   string
	Value Expr
}

// Pair creates a key-value pair for Object().
func Pair(key string, value Expr) KV { return KV{Key: key, Value: value} }

// objectLiteral represents a JavaScript object literal.
type objectLiteral struct {
	pairs []KV
}

func (o objectLiteral) js(sb *jsBuf) {
	sb.WriteString("{")
	for i, kv := range o.pairs {
		if i > 0 {
			sb.WriteString(", ")
		}
		writeJSONString(sb, kv.Key)
		sb.WriteString(": ")
		kv.Value.js(sb)
	}
	sb.WriteString("}")
}

// Object creates a JavaScript object literal from key-value pairs.
func Object(pairs ...KV) Expr { return Expr{node: objectLiteral{pairs}} }

// regexLiteral represents a JavaScript regular-expression literal.
type regexLiteral struct {
	pattern string
	flags   string
}

func (r regexLiteral) js(sb *jsBuf) {
	sb.WriteByte('/')
	sb.WriteString(r.pattern)
	sb.WriteByte('/')
	sb.WriteString(r.flags)
}

// Regex creates a JavaScript regular-expression literal: /pattern/flags.
//
// The pattern and flags are emitted VERBATIM — no escaping or validation is
// performed. The caller is responsible for supplying a valid JS regex literal
// body; in particular any literal "/" inside pattern must already be escaped
// as "\\/", otherwise the emitted literal terminates early and produces
// invalid JavaScript.
//
//	Regex("^user_", "i")   =>  /^user_/i
//	Regex("\\d+", "")      =>  /\d+/
//	Regex("a\\/b", "g")    =>  /a\/b/g
func Regex(pattern, flags string) Expr {
	return Expr{node: regexLiteral{pattern: pattern, flags: flags}}
}

// identifier represents a bare identifier reference.
type identifier string

func (i identifier) js(sb *jsBuf) { sb.WriteString(string(i)) }

// Ident creates a JavaScript identifier reference.
// This should be used for variable names, not for string literals.
func Ident(name string) Expr { return Expr{node: identifier(name)} }

// This creates the special "this" identifier.
func This() Expr { return Expr{node: identifier("this")} }

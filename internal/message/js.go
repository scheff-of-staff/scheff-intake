package message

import (
	"strings"
	"unicode/utf16"
)

// The n8n workflows intake replaces were JavaScript; these reproduce the
// few JS string semantics their parsing depends on.

// JSSpace is the body of JavaScript's \s character class.
const JSSpace = `\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

// IsJSSpace reports whether r is in JavaScript's \s.
func IsJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// TrimJS is String.prototype.trim.
func TrimJS(s string) string { return strings.TrimFunc(s, IsJSSpace) }

// LenJS is .length (UTF-16 code units).
func LenJS(s string) int { return len(utf16.Encode([]rune(s))) }

// SliceJS is .slice(0, n): the first n UTF-16 code units. A surrogate
// pair cut in half becomes U+FFFD, which is what a lone surrogate turns
// into once it is JSON-encoded on its way to the next service.
func SliceJS(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

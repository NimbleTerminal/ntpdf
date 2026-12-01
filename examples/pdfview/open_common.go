// examples/pdfview/open_common.go: shared messages and terminal path-drop parser.

package main

import (
	"net/url"
	"runtime"
	"strings"
)

// openPDFDataMsg delivers in-memory PDF bytes (used by browser WASM file picker / drag-and-drop).
type openPDFDataMsg struct {
	name string
	data []byte
}

// openPDFErrMsg surfaces an open/drop error without discarding the currently displayed PDF.
type openPDFErrMsg struct {
	err error
}

// parseDroppedPath extracts a filesystem path from a terminal bracketed-paste
// payload (such as dragging a .pdf from Finder or a file manager onto the terminal).
func parseDroppedPath(raw string) (string, bool) {
	return parseDroppedPathForOS(raw, runtime.GOOS)
}

func parseDroppedPathForOS(raw, goos string) (string, bool) {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if s == "" || strings.ContainsRune(s, 0) {
		return "", false
	}

	// Unwrap single-quoted ('/path/with '\''quote'\''.pdf') or double-quoted paths first.
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		inner := s[1 : len(s)-1]
		s = strings.ReplaceAll(inner, `'\''`, `'`)
	} else if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		inner := s[1 : len(s)-1]
		var b strings.Builder
		b.Grow(len(inner))
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) && (inner[i+1] == '"' || inner[i+1] == '\\') {
				i++
			}
			b.WriteByte(inner[i])
		}
		s = b.String()
	} else if goos != "windows" && !strings.HasPrefix(s, "file://") {
		// Unescape POSIX shell backslash escapes emitted by Finder / Kitty / Ghostty / WezTerm.
		var b strings.Builder
		b.Grow(len(s))
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
			}
			b.WriteByte(s[i])
		}
		s = b.String()
	}

	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) {
			return "", false
		}
		p, err := url.PathUnescape(u.Path)
		if err != nil || p == "" {
			return "", false
		}
		// file:///C:/foo.pdf -> C:/foo.pdf on Windows.
		if goos == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		s = p
	}

	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	return s, true
}

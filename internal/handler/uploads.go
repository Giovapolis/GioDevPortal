package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
)

// sniffLen is the number of leading bytes net/http uses to detect a type.
const sniffLen = 512

// maxFileNameLen caps the stored/emitted file name length in runes.
const maxFileNameLen = 120

// sniffUpload detects the MIME type from the file bytes and returns a reader
// that still yields the complete file.
//
// The client-declared Content-Type is deliberately ignored: it is trivially
// spoofable and, when persisted and replayed on download, turns any upload into
// a stored-XSS payload served from our own origin.
func sniffUpload(f io.Reader) (string, io.Reader, error) {
	head := make([]byte, sniffLen)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", nil, err
	}
	head = head[:n]
	detected := http.DetectContentType(head)
	return detected, io.MultiReader(bytes.NewReader(head), f), nil
}

// baseContentType strips parameters such as "; charset=utf-8".
func baseContentType(ct string) string {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}

// activeContentTypes are types a browser may execute or render as markup.
// They are downgraded to a binary download stream.
var activeContentTypes = map[string]bool{
	"text/html":                     true,
	"text/xml":                      true,
	"application/xhtml+xml":         true,
	"application/xml":               true,
	"image/svg+xml":                 true,
	"application/javascript":        true,
	"text/javascript":               true,
	"application/ecmascript":        true,
	"text/ecmascript":               true,
	"application/x-shockwave-flash": true,
}

// neutralContentType keeps the sniffed type unless it could execute on our
// origin, in which case it becomes an opaque binary.
func neutralContentType(detected string) string {
	if activeContentTypes[baseContentType(detected)] {
		return "application/octet-stream"
	}
	return detected
}

// proofContentTypes is the allowlist for payment receipts. A receipt is a PDF or
// a photo of a transfer; anything else is rejected at upload time.
var proofContentTypes = map[string]bool{
	"application/pdf": true,
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"image/gif":       true,
}

func isAllowedProofType(detected string) bool {
	return proofContentTypes[baseContentType(detected)]
}

// safeServingContentType restricts a stored type to the proof allowlist. Rows
// created before type sniffing existed may hold arbitrary values, so the check
// is repeated when serving.
func safeServingContentType(stored string) string {
	if isAllowedProofType(stored) {
		return baseContentType(stored)
	}
	return "application/octet-stream"
}

// safeFileName makes a name safe to place inside a Content-Disposition header
// and safe to display, stripping quotes, separators and control characters.
func safeFileName(name string) string {
	name = strings.TrimSpace(filepath.Base(filepath.ToSlash(name)))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20, r == 0x7f, r == '"', r == '\\', r == '/', r == ';':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		out = "archivo"
	}
	if runes := []rune(out); len(runes) > maxFileNameLen {
		out = string(runes[:maxFileNameLen])
	}
	return out
}

// attachmentDisposition builds a header value that always forces a download.
func attachmentDisposition(name string) string {
	return fmt.Sprintf("attachment; filename=%q", safeFileName(name))
}

// inlineDisposition renders the file in the browser only for allowlisted,
// non-executable types; anything else is forced to download.
func inlineDisposition(contentType, name string) string {
	if isAllowedProofType(contentType) {
		return fmt.Sprintf("inline; filename=%q", safeFileName(name))
	}
	return attachmentDisposition(name)
}

var safeExtPattern = regexp.MustCompile(`^\.[a-z0-9]{1,8}$`)

// safeExt derives a harmless storage extension. The name supplied by the client
// is untrusted and filepath.Ext can return separators for names such as
// "x./../../etc/passwd", so the value is validated before being used in a key.
func safeExt(filename, contentType string) string {
	ext := strings.ToLower(filepath.Ext(safeFileName(filename)))
	if safeExtPattern.MatchString(ext) {
		return ext
	}
	switch baseContentType(contentType) {
	case "application/pdf":
		return ".pdf"
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "text/plain":
		return ".txt"
	}
	return ""
}

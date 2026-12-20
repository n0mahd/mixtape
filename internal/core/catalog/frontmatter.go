package catalog

import (
	"errors"
	"strings"
)

// Frontmatter holds the raw YAML block at the top of a Markdown file.
type Frontmatter string

// ErrUnclosedFrontmatter is returned when a Markdown file opens "---" without closing it.
var ErrUnclosedFrontmatter = errors.New("the file starts a frontmatter block (---) but never closes it")

// SplitFrontmatter splits "---\n<yaml>\n---\n<body>" into its optional frontmatter
// and remaining body. A file that does not begin with "---" has no frontmatter.
func SplitFrontmatter(text string) (fm Frontmatter, hasFM bool, body string, err error) {
	text = strings.TrimPrefix(text, "\ufeff")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(text, "---\r\n")
	}
	if !ok {
		return "", false, text, nil
	}
	offset := 0
	for offset < len(rest) {
		nl := strings.IndexByte(rest[offset:], '\n')
		var line string
		if nl < 0 {
			line = rest[offset:]
		} else {
			line = rest[offset : offset+nl+1]
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "---" {
			return Frontmatter(rest[:offset]), true, rest[offset+len(line):], nil
		}
		offset += len(line)
	}
	return "", false, "", ErrUnclosedFrontmatter
}

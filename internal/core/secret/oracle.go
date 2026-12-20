package secret

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
)

// OracleLines implements the naive, non-prefiltered version of Lines (matching
// crates/mixtape-core/src/catalog/secret/oracle.rs). Differential tests in both
// internal/core/secret and internal/core/scan verify that Lines matches OracleLines
// on every input.
func OracleLines(text string) []int {
	shell := isShellShebang(text)
	var lines []string
	rest := text
	for {
		line, rem, ok := nextLine(rest)
		if !ok {
			break
		}
		lines = append(lines, line)
		rest = rem
	}

	var found []int
	for i := range lines {
		next := ""
		hasNext := i+1 < len(lines)
		if hasNext {
			next = lines[i+1]
		}
		if privateKeyBlock(lines[i], next, hasNext) {
			found = append(found, i+1)
		}
	}
	for _, ll := range oracleLogicalLines(lines) {
		if oracleSecretInLine(ll.line, shell) {
			found = append(found, ll.num)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

type logicalLine struct {
	num  int
	line string
}

func oracleLogicalLines(lines []string) []logicalLine {
	out := make([]logicalLine, 0, len(lines))
	var buf []byte
	hasCurrent := false
	currentN := 0
	hasOpenParen := false
	hasCloseParen := false
	open := false

	flush := func() {
		if hasCurrent {
			out = append(out, logicalLine{num: currentN, line: string(buf)})
			hasCurrent = false
		}
	}

	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimLeftFunc(line, unicode.IsSpace)
		continues := open && len(t) > 0 && (t[0] == '"' || t[0] == '\'')
		if continues && hasCurrent {
			q := t[0]
			seg := t
			if len(buf) > 0 && buf[len(buf)-1] == q {
				buf = buf[:len(buf)-1]
				seg = t[1:]
			}
			buf = append(buf, seg...)
			if strings.IndexByte(seg, ')') >= 0 {
				hasCloseParen = true
			}
		} else {
			flush()
			hasCurrent = true
			currentN = i + 1
			buf = append(buf[:0], line...)
			hasOpenParen = strings.IndexByte(line, '(') >= 0
			hasCloseParen = strings.IndexByte(line, ')') >= 0
		}
		trimmed := bytes.TrimRightFunc(buf, unicode.IsSpace)
		open = len(trimmed) > 0 &&
			(trimmed[len(trimmed)-1] == '"' || trimmed[len(trimmed)-1] == '\'') &&
			hasOpenParen && !hasCloseParen
	}
	flush()
	joints := [4]string{`" + "`, `' + '`, `"+"`, `'+'`}
	for i := range out {
		for _, joint := range joints {
			out[i].line = strings.ReplaceAll(out[i].line, joint, "")
		}
	}
	return out
}

func oracleSecretInLine(line string, shell bool) bool {
	comment := isCommentLine(line)
	shaped := webhookURL(line) || botToken(line) || oracleHasShapedTokenWord(line)
	if shaped || comment {
		return shaped
	}
	return passwordInURL(line) ||
		expansionDefault(line, shell) ||
		schemeLiteral(line) ||
		commandCredential(line) ||
		authTuple(line, shell) ||
		assignedLiteralScan(line, shell, false)
}

func oracleHasShapedTokenWord(line string) bool {
	start := -1
	for i, c := range line {
		part := isRuneASCIIAlnum(c) || c == '_' || c == '-' || c == '.'
		if part {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			s := start
			start = -1
			variable := s > 0 && (line[s-1] == '$' || (line[s-1] == '{' && s > 1 && line[s-2] == '$'))
			if !variable {
				w := line[s:i]
				if knownToken(w) || oracleJWT(w) {
					return true
				}
			}
		}
	}
	if start >= 0 {
		s := start
		variable := s > 0 && (line[s-1] == '$' || (line[s-1] == '{' && s > 1 && line[s-2] == '$'))
		if !variable {
			w := line[s:]
			if knownToken(w) || oracleJWT(w) {
				return true
			}
		}
	}
	return false
}

func oracleJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || !strings.HasPrefix(token, "eyJ") {
		return false
	}
	for _, p := range parts {
		if len(p) < 4 {
			return false
		}
		for _, c := range p {
			if !isRuneASCIIAlnum(c) && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

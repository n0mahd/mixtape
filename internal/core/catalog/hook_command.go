package catalog

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// OwnFolder is the relative invocation prefix used inside run.sh for a script
// carried inside a hook's own folder.
const OwnFolder = `"$(dirname "$0")/`

const (
	markerHome = '\x01'
	markerOwn  = '\x02'
	markerVar  = '\x03'
)

// PathAt is the sealed sum type locating a path referenced by a hook command.
//
//sumtype:decl
type PathAt interface {
	isPathAt()
	Shown() string
}

// PathAtHome is a path under the login's home directory (Rest is empty for ~ itself).
type PathAtHome struct{ Rest string }

func (PathAtHome) isPathAt() {}

// Shown formats p as "~" or "~/rest".
func (p PathAtHome) Shown() string {
	if p.Rest == "" {
		return "~"
	}
	return "~/" + p.Rest
}

// PathAtAbsolute is an absolute filesystem path.
type PathAtAbsolute struct{ Path string }

func (PathAtAbsolute) isPathAt() {}

// Shown returns the absolute path.
func (p PathAtAbsolute) Shown() string { return p.Path }

// PathAtOwn is a file inside the hook's own folder called via OwnFolder.
type PathAtOwn struct{ File string }

func (PathAtOwn) isPathAt() {}

// Shown returns the filename inside the hook's folder.
func (p PathAtOwn) Shown() string { return p.File }

// ByteSpan is a half-open byte range [Start, End) within a command string.
type ByteSpan struct {
	Start int
	End   int
}

// HookScript represents one local script executed by a hook command.
type HookScript struct {
	Path        PathAt
	Interpreter bool
	Span        ByteSpan
}

// CommandLine summarizes every local script and path referenced by a hook command line.
type CommandLine struct {
	Scripts []HookScript
	Also    []string
	AlsoAt  []PathAt
	Unclear *string
}

// SingleScript returns the unique script executed by c when len(c.Scripts) == 1.
func (c CommandLine) SingleScript() (HookScript, bool) {
	if len(c.Scripts) == 1 {
		return c.Scripts[0], true
	}
	return HookScript{}, false
}

// ScriptsOutside returns all scripts in c that live outside the hook's own folder.
func (c CommandLine) ScriptsOutside() []HookScript {
	var out []HookScript
	for _, s := range c.Scripts {
		if _, own := s.Path.(PathAtOwn); !own {
			out = append(out, s)
		}
	}
	return out
}

// Outside lists every local path outside the hook's own folder (scripts first, deduplicated).
func (c CommandLine) Outside() []string {
	var out []string
	for _, s := range c.ScriptsOutside() {
		p := s.Path.Shown()
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, p := range c.Also {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Rewrite replaces the single executed script's word with `"$(dirname "$0")/<file>"`.
func (c CommandLine) Rewrite(command, file string) (string, bool) {
	s, ok := c.SingleScript()
	if !ok || !PlainFileName(file) || s.Span.Start < 0 || s.Span.End > len(command) || s.Span.Start > s.Span.End {
		return "", false
	}
	return command[:s.Span.Start] + OwnFolder + file + `"` + command[s.Span.End:], true
}

// PlainFileName reports whether name is safe inside a hook's folder and unquoted in run.sh.
func PlainFileName(name string) bool {
	if name == "" || len(name) > 100 || strings.HasPrefix(name, ".") {
		return false
	}
	for i := range len(name) {
		b := name[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

// WrapperLine extracts the single command line from a Bring-in wrapper script
// (sh/bash shebang, blank/comment lines, and exactly one non-continued command line).
func WrapperLine(script string) (string, bool) {
	if script == "" {
		return "", false
	}
	lines := strings.Split(strings.TrimSuffix(script, "\n"), "\n")
	if len(lines) == 0 {
		return "", false
	}
	shebang := strings.TrimRight(lines[0], " \t\r")
	switch shebang {
	case "#!/bin/sh", "#!/bin/bash", "#!/usr/bin/env sh", "#!/usr/bin/env bash":
	default:
		return "", false
	}
	found := ""
	hasFound := false
	for _, line := range lines[1:] {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if hasFound || strings.HasSuffix(t, `\`) {
			return "", false
		}
		found = t
		hasFound = true
	}
	return found, hasFound
}

type shWord struct {
	text  string
	span  ByteSpan
	glob  bool
	subst bool
}

type shTok struct {
	isOp bool
	word shWord
	op   string
}

const shOperators = "\n|&;<>()`"

func isShOperator(b byte) bool {
	return strings.IndexByte(shOperators, b) >= 0
}

func lexSh(command string) ([]shTok, string) {
	var toks []shTok
	var cur *shWord
	flush := func(end int) {
		if cur != nil {
			cur.span.End = end
			toks = append(toks, shTok{word: *cur})
			cur = nil
		}
	}

	i := 0
	for i < len(command) {
		c := command[i]
		if c == ' ' || c == '\t' {
			flush(i)
			i++
			continue
		}
		if c == '#' && cur == nil {
			break
		}
		if isShOperator(c) {
			op := ""
			if (c == '<' || c == '>') && cur != nil && cur.text != "" &&
				allHookDigits(cur.text) && cur.span.Start+len(cur.text) == i {
				op = cur.text
				cur = nil
			}
			flush(i)
			var opBuf strings.Builder
			opBuf.WriteString(op)
			for i < len(command) && isShOperator(command[i]) {
				opBuf.WriteByte(command[i])
				i++
			}
			toks = append(toks, shTok{isOp: true, op: opBuf.String()})
			continue
		}

		tildeExpands := cur == nil || (cur.span.Start+len(cur.text) == i &&
			isAssignment(cur.text) &&
			(strings.HasSuffix(cur.text, "=") || strings.HasSuffix(cur.text, ":")))
		if cur == nil {
			cur = &shWord{span: ByteSpan{Start: i, End: i}}
		}
		switch c {
		case '\'':
			end := strings.IndexByte(command[i+1:], '\'')
			if end < 0 {
				return nil, "a quote isn't closed"
			}
			cur.text += command[i+1 : i+1+end]
			i += end + 2
		case '"':
			nextI, errMsg := lexDoubleQuoted(command, i, cur)
			if errMsg != "" {
				return nil, errMsg
			}
			i = nextI
		case '\\':
			if i+1 < len(command) {
				r, sz := utf8.DecodeRuneInString(command[i+1:])
				cur.text += string(r)
				i += 1 + sz
			} else {
				i++
			}
		case '$':
			i = lexDollar(command, i, cur)
		case '~':
			ends := i+1 >= len(command) || command[i+1] == '/' || command[i+1] == ' ' || command[i+1] == '\t' || command[i+1] == ':'
			if tildeExpands && ends {
				cur.text += string(markerHome)
			} else {
				cur.text += "~"
			}
			i++
		default:
			if c == '*' || c == '?' || c == '[' {
				cur.glob = true
			}
			r, sz := utf8.DecodeRuneInString(command[i:])
			cur.text += string(r)
			i += sz
		}
	}
	flush(min(i, len(command)))
	return toks, ""
}

func lexDoubleQuoted(command string, i int, w *shWord) (int, string) {
	if w.text == "" && strings.HasPrefix(command[i:], OwnFolder) {
		w.text += string(markerOwn) + "/"
		i += len(OwnFolder)
	} else {
		i++
	}
	for {
		if i >= len(command) {
			return 0, "a quote isn't closed"
		}
		b := command[i]
		switch {
		case b == '"':
			return i + 1, ""
		case b == '\\' && i+1 < len(command) && (command[i+1] == '"' || command[i+1] == '\\' || command[i+1] == '$' || command[i+1] == '`'):
			w.text += string(command[i+1])
			i += 2
		case b == '$':
			i = lexDollar(command, i, w)
		case b == '`':
			w.subst = true
			w.text += string(markerVar)
			i++
		default:
			r, sz := utf8.DecodeRuneInString(command[i:])
			w.text += string(r)
			i += sz
		}
	}
}

func lexDollar(command string, i int, w *shWord) int {
	rest := command[i+1:]
	for _, form := range [...]string{"{HOME}", "HOME"} {
		if after, ok := strings.CutPrefix(rest, form); ok {
			ends := true
			if after != "" {
				b := after[0]
				if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' {
					ends = false
				}
			}
			if ends {
				w.text += string(markerHome)
				return i + 1 + len(form)
			}
		}
	}
	if strings.HasPrefix(rest, "(") {
		w.subst = true
	}
	w.text += string(markerVar)
	if inner, ok := strings.CutPrefix(rest, "{"); ok {
		if e := strings.IndexByte(inner, '}'); e >= 0 {
			return i + 2 + e + 1
		}
		return len(command)
	}
	nameLen := 0
	for nameLen < len(rest) {
		b := rest[nameLen]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' {
			nameLen++
		} else {
			break
		}
	}
	if nameLen > 0 {
		return i + 1 + nameLen
	}
	if rest == "" {
		return i + 1
	}
	_, sz := utf8.DecodeRuneInString(rest)
	return i + 1 + sz
}

func allHookDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

type namedPathKind uint8

const (
	namedAt namedPathKind = iota + 1
	namedRelative
	namedUnsure
)

type namedPath struct {
	kind   namedPathKind
	at     PathAt
	shown  string
	reason string
}

func shownMarkers(text string) string {
	s := strings.ReplaceAll(text, string(markerHome), "~")
	s = strings.ReplaceAll(s, string(markerOwn), ".")
	s = strings.ReplaceAll(s, string(markerVar), "$…")
	return s
}

var devicePaths = [...]string{"/dev/null", "/dev/stdin", "/dev/stdout", "/dev/stderr"}

func namedPiece(piece string) (namedPath, bool) {
	piece = strings.TrimPrefix(piece, "@")
	if piece == "" || slices.Contains(devicePaths[:], piece) {
		return namedPath{}, false
	}
	climbs := false
	for seg := range strings.SplitSeq(piece, "/") {
		if seg == ".." {
			climbs = true
			break
		}
	}
	if strings.ContainsRune(piece, markerVar) {
		if strings.Contains(piece, "/") {
			return namedPath{kind: namedUnsure, shown: shownMarkers(piece), reason: "a variable in a path"}, true
		}
		return namedPath{}, false
	}
	first, firstSz := utf8.DecodeRuneInString(piece)
	if strings.ContainsAny(piece[firstSz:], string(markerHome)+string(markerOwn)) {
		return namedPath{kind: namedUnsure, shown: shownMarkers(piece), reason: "a home path inside a word"}, true
	}
	switch {
	case first == markerHome:
		tail := piece[firstSz:]
		if tail != "" && !strings.HasPrefix(tail, "/") {
			return namedPath{}, false
		}
		if climbs {
			return namedPath{kind: namedUnsure, shown: shownMarkers(piece), reason: "`..` in a path"}, true
		}
		return namedPath{kind: namedAt, at: PathAtHome{Rest: strings.TrimLeft(tail, "/")}}, true
	case first == markerOwn:
		file := strings.TrimLeft(piece[firstSz:], "/")
		if PlainFileName(file) {
			return namedPath{kind: namedAt, at: PathAtOwn{File: file}}, true
		}
		return namedPath{kind: namedUnsure, shown: shownMarkers(piece), reason: "an odd file name"}, true
	case first == '/' && climbs:
		return namedPath{kind: namedUnsure, shown: piece, reason: "`..` in a path"}, true
	case first == '/':
		return namedPath{kind: namedAt, at: PathAtAbsolute{Path: piece}}, true
	case first == '~':
		return namedPath{kind: namedUnsure, shown: piece, reason: "a ~ the shell won't expand"}, true
	case strings.HasPrefix(piece, "./") || strings.HasPrefix(piece, "../"):
		return namedPath{kind: namedRelative, shown: piece}, true
	default:
		return namedPath{}, false
	}
}

func pathsInWord(text string) []namedPath {
	if strings.Contains(text, "://") {
		return nil
	}
	whole, hasWhole := namedPiece(text)
	if hasWhole && (whole.kind == namedAt || whole.kind == namedRelative) {
		return []namedPath{whole}
	}
	if strings.ContainsAny(text, "=,: ") && strings.ContainsAny(text, "=:,") {
		var parts []namedPath
		for _, seg := range strings.FieldsFunc(text, func(r rune) bool {
			return r == '=' || r == ',' || r == ':'
		}) {
			if n, ok := namedPiece(seg); ok {
				parts = append(parts, n)
			}
		}
		if len(parts) > 0 {
			return parts
		}
	}
	if hasWhole {
		return []namedPath{whole}
	}
	if strings.ContainsAny(text, " \t") {
		for _, w := range strings.Fields(text) {
			if strings.HasPrefix(w, "/") || strings.HasPrefix(w, "~") ||
				strings.HasPrefix(w, string(markerHome)) || strings.HasPrefix(w, "./") {
				return []namedPath{{kind: namedUnsure, shown: shownMarkers(text), reason: "paths inside a quoted string"}}
			}
		}
	}
	return nil
}

type shInterpreter struct {
	sub    []string
	flags  []string
	valued []string
}

func lookupInterpreter(base string) (shInterpreter, bool) {
	isPython := base == "python"
	if !isPython {
		if v, ok := strings.CutPrefix(base, "python"); ok && v != "" {
			isPython = true
			for i := range len(v) {
				if (v[i] < '0' || v[i] > '9') && v[i] != '.' {
					isPython = false
					break
				}
			}
		}
	}
	switch {
	case isPython:
		return shInterpreter{
			flags:  []string{"-u", "-B", "-I", "-E", "-s", "-S", "-O", "-OO", "-q"},
			valued: []string{"-W", "-X"},
		}, true
	case base == "sh" || base == "bash" || base == "zsh" || base == "dash" || base == "ksh":
		return shInterpreter{
			flags: []string{"-e", "-u", "-x", "-eu", "-ue", "-ex", "-xe", "-eux", "-l"},
		}, true
	case base == "node":
		return shInterpreter{flags: []string{"--no-warnings", "--enable-source-maps"}}, true
	case base == "ruby" || base == "perl":
		return shInterpreter{flags: []string{"-w"}}, true
	case base == "deno":
		return shInterpreter{
			sub:   []string{"run"},
			flags: []string{"-A", "-q", "--quiet", "--allow-all", "--allow-read", "--allow-env", "--allow-run", "--allow-net", "--allow-write", "--no-prompt"},
		}, true
	case base == "uv":
		return shInterpreter{
			sub:    []string{"run"},
			flags:  []string{"--script", "-q", "--quiet", "--no-project", "--isolated", "--frozen", "--offline"},
			valued: []string{"--with", "--python", "-p"},
		}, true
	case base == "bun":
		return shInterpreter{flags: []string{"run"}}, true
	default:
		return shInterpreter{}, false
	}
}

var systemPrefixes = [...]string{"/usr/", "/bin/", "/sbin/", "/opt/"}

func isSystemPath(text string) bool {
	for _, p := range systemPrefixes {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

func lastSlashPart(text string) string {
	if idx := strings.LastIndexByte(text, '/'); idx >= 0 {
		return text[idx+1:]
	}
	return text
}

func isAssignment(text string) bool {
	name, _, ok := strings.Cut(text, "=")
	if !ok || name == "" || (name[0] >= '0' && name[0] <= '9') {
		return false
	}
	for i := range len(name) {
		b := name[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '_' {
			return false
		}
	}
	return true
}

type shRedirectKind uint8

const (
	redirNone shRedirectKind = iota
	redirOut
	redirIn
	redirHere
)

func classifyRedirect(op string) shRedirectKind {
	trimmed := strings.TrimLeft(op, "0123456789")
	switch trimmed {
	case ">", ">>", ">|", "&>", "&>>", ">&":
		return redirOut
	case "<", "<&":
		return redirIn
	case "<<<":
		return redirHere
	default:
		return redirNone
	}
}

func isHarmlessRedirect(op string, next *shTok) bool {
	if next == nil || next.isOp {
		return false
	}
	if op == "&>" || op == "&>>" {
		return next.word.text == "/dev/null"
	}
	fd := strings.TrimRight(op, ">&")
	if len(fd) > 1 || (fd != "" && !allHookDigits(fd)) {
		return false
	}
	kind := op[len(fd):]
	switch kind {
	case ">", ">>":
		return next.word.text == "/dev/null"
	case ">&":
		return len(next.word.text) == 1 && allHookDigits(next.word.text)
	default:
		return false
	}
}

type cmdReader struct {
	words []shWord
	out   CommandLine
}

func (r *cmdReader) note(why string) {
	if r.out.Unclear == nil {
		w := why
		r.out.Unclear = &w
	}
}

func (r *cmdReader) add(n namedPath) {
	var shown string
	switch n.kind {
	case namedAt:
		shown = n.at.Shown()
		if !slices.Contains(r.out.AlsoAt, n.at) {
			r.out.AlsoAt = append(r.out.AlsoAt, n.at)
		}
	case namedRelative:
		r.note(fmt.Sprintf("%s is relative to wherever the agent runs", n.shown))
		shown = n.shown
	case namedUnsure:
		r.note(fmt.Sprintf("%s (%s)", n.reason, n.shown))
		shown = n.shown
	}
	if !slices.Contains(r.out.Also, shown) {
		r.out.Also = append(r.out.Also, shown)
	}
}

func (r *cmdReader) args(from int) {
	for k := from; k < len(r.words); k++ {
		w := r.words[k]
		if w.subst {
			r.note("a command inside the command")
		}
		for _, n := range pathsInWord(w.text) {
			r.add(n)
		}
		if w.glob && (strings.Contains(w.text, "/") || strings.ContainsRune(w.text, markerHome)) {
			r.note(fmt.Sprintf("a pattern (%s)", shownMarkers(w.text)))
		}
	}
}

func (r *cmdReader) prefix() int {
	at := 0
	for {
		for at < len(r.words) && isAssignment(r.words[at].text) {
			_, val, _ := strings.Cut(r.words[at].text, "=")
			for _, n := range pathsInWord(val) {
				r.add(n)
			}
			at++
		}
		if at >= len(r.words) {
			return at
		}
		w := r.words[at]
		base := lastSlashPart(w.text)
		namedSo := w.text == base || isSystemPath(w.text)
		if !namedSo || !slices.Contains([]string{"env", "exec", "command", "nohup", "nice", "timeout"}, base) {
			return at
		}
		at++
		switch base {
		case "nice":
			at = r.skipNice(at)
		case "timeout":
			at = r.skipTimeout(at)
		}
		if at < len(r.words) && strings.HasPrefix(r.words[at].text, "-") {
			r.note(fmt.Sprintf("an option to %s", base))
			return at
		}
	}
}

func (r *cmdReader) skipNice(at int) int {
	if at >= len(r.words) {
		return at
	}
	t := r.words[at].text
	if t == "-n" {
		return at + 2
	}
	if len(t) > 1 && strings.HasPrefix(t, "-") && allHookDigits(t[1:]) {
		return at + 1
	}
	return at
}

func (r *cmdReader) skipTimeout(at int) int {
	for at < len(r.words) {
		t := r.words[at].text
		switch {
		case t == "-s" || t == "-k" || t == "--signal" || t == "--kill-after":
			at += 2
		case t == "--foreground" || t == "--preserve-status" || t == "-v" || t == "--verbose" ||
			strings.HasPrefix(t, "--signal=") || strings.HasPrefix(t, "--kill-after="):
			at++
		default:
			goto checkDur
		}
	}
checkDur:
	isDuration := func(t string) bool {
		n := strings.TrimRight(t, "smhd")
		if n == "" {
			return false
		}
		for i := range len(n) {
			if (n[i] < '0' || n[i] > '9') && n[i] != '.' {
				return false
			}
		}
		return true
	}
	if at < len(r.words) && isDuration(r.words[at].text) {
		return at + 1
	}
	r.note("timeout without a duration Mixtape can read")
	return at
}

func (r *cmdReader) interpreted(at int, how shInterpreter) (int, bool, int) {
	j := at + 1
	if len(how.sub) > 0 {
		if j >= len(r.words) || !slices.Contains(how.sub, r.words[j].text) {
			return 0, false, j
		}
		j++
	}
	for j < len(r.words) {
		w := r.words[j]
		if slices.Contains(how.flags, w.text) {
			j++
		} else if slices.Contains(how.valued, w.text) {
			if j+1 < len(r.words) {
				for _, n := range pathsInWord(r.words[j+1].text) {
					r.add(n)
				}
			}
			j += 2
		} else {
			break
		}
	}
	if j >= len(r.words) {
		return 0, false, j
	}
	w := r.words[j]
	n, ok := namedPiece(w.text)
	if ok {
		switch n.kind {
		case namedAt:
			return j, true, j + 1
		case namedRelative:
			r.note(fmt.Sprintf("%s is relative to wherever the agent runs", n.shown))
		case namedUnsure:
			r.note(fmt.Sprintf("%s (%s)", n.reason, n.shown))
		}
	} else if strings.HasPrefix(w.text, "-") {
		r.unknownOption(j)
	} else if strings.ContainsAny(w.text, "/.") {
		r.note(fmt.Sprintf("%s is relative to wherever the agent runs", shownMarkers(w.text)))
	}
	return 0, false, j
}

func (r *cmdReader) unknownOption(j int) {
	for k := j; k < len(r.words); k++ {
		if len(pathsInWord(r.words[k].text)) > 0 {
			r.note(fmt.Sprintf("an option Mixtape doesn't know (%s)", shownMarkers(r.words[j].text)))
			return
		}
	}
}

func (r *cmdReader) program(at int) (scriptIdx int, hasScript, byInterpreter bool, argsFrom int) {
	prog := r.words[at]
	if prog.subst || strings.HasPrefix(prog.text, string(markerVar)) {
		r.note(fmt.Sprintf("the program is a variable (%s)", shownMarkers(prog.text)))
		return 0, false, false, at + 1
	}
	if how, ok := lookupInterpreter(lastSlashPart(prog.text)); ok {
		if !isSystemPath(prog.text) {
			if n, okNamed := namedPiece(prog.text); okNamed && n.kind == namedAt {
				r.add(n)
			}
		}
		idx, found, nextArgs := r.interpreted(at, how)
		return idx, found, true, nextArgs
	}
	if isSystemPath(prog.text) {
		return 0, false, false, at + 1
	}
	if n, ok := namedPiece(prog.text); ok {
		switch n.kind {
		case namedAt:
			return at, true, false, at + 1
		case namedRelative:
			r.note(fmt.Sprintf("%s is relative to wherever the agent runs", n.shown))
		case namedUnsure:
			r.note(fmt.Sprintf("%s (%s)", n.reason, n.shown))
		}
	} else if strings.Contains(prog.text, "/") {
		r.note(fmt.Sprintf("%s is relative to wherever the agent runs", shownMarkers(prog.text)))
	}
	return 0, false, false, at + 1
}

func (r *cmdReader) target(kind shRedirectKind, w shWord) {
	if w.subst {
		r.note("a command inside the command")
	}
	for _, n := range pathsInWord(w.text) {
		if (kind == redirOut || kind == redirHere) && n.kind == namedAt {
			shown := n.at.Shown()
			if !slices.Contains(r.out.Also, shown) {
				r.out.Also = append(r.out.Also, shown)
			}
		} else {
			r.add(n)
		}
	}
}

func (r *cmdReader) simple() {
	at := r.prefix()
	var scriptAt int
	var hasScript, byInterp bool
	argsFrom := at
	if at < len(r.words) {
		scriptAt, hasScript, byInterp, argsFrom = r.program(at)
	}
	if hasScript {
		w := r.words[scriptAt]
		if w.glob {
			r.note(fmt.Sprintf("a pattern (%s)", shownMarkers(w.text)))
			for _, n := range pathsInWord(w.text) {
				r.add(n)
			}
		} else if n, ok := namedPiece(w.text); ok && n.kind == namedAt {
			r.out.Scripts = append(r.out.Scripts, HookScript{
				Path:        n.at,
				Interpreter: byInterp,
				Span:        w.span,
			})
		}
	}
	r.args(argsFrom)
}

// ReadHookCommand analyzes a hook shell command line as `sh -c` would read it.
func ReadHookCommand(command string) CommandLine {
	toks, errMsg := lexSh(command)
	if errMsg != "" {
		msg := errMsg
		return CommandLine{Unclear: &msg}
	}
	joined := false
	heredoc := false
	simple := [][]shWord{{}}
	type redirTarget struct {
		kind shRedirectKind
		word shWord
	}
	var targets []redirTarget

	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		if !tok.isOp {
			simple[len(simple)-1] = append(simple[len(simple)-1], tok.word)
			continue
		}
		var nextTok *shTok
		if i+1 < len(toks) {
			nextTok = &toks[i+1]
		}
		if isHarmlessRedirect(tok.op, nextTok) {
			i++
			continue
		}
		rk := classifyRedirect(tok.op)
		if rk != redirNone && nextTok != nil && !nextTok.isOp {
			targets = append(targets, redirTarget{kind: rk, word: nextTok.word})
			i++
			continue
		}
		trimmedOp := strings.TrimLeft(tok.op, "0123456789")
		if trimmedOp == "<<" || trimmedOp == "<<-" {
			heredoc = true
			i++
			continue
		}
		joined = true
		simple = append(simple, []shWord{})
	}

	var out CommandLine
	for _, words := range simple {
		if len(words) == 0 {
			continue
		}
		r := cmdReader{words: words, out: out}
		r.simple()
		out = r.out
	}
	r := cmdReader{out: out}
	if heredoc {
		r.note("a here-document (<<EOF), whose lines a one-line command can't hold")
	}
	for _, t := range targets {
		r.target(t.kind, t.word)
	}
	out = r.out
	if joined && (len(out.Scripts) > 0 || len(out.Also) > 0) && out.Unclear == nil {
		msg := "it joins commands (|, &&, ;)"
		out.Unclear = &msg
	}
	return out
}

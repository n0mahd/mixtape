// Package scan implements Mixtape's zero-regex, linear-time content scanner.
//
// It flags risky text without blocking and delegates all secret detection to
// internal/core/secret. This package is pure Go (stdlib only, zero I/O, zero regexp)
// and matches crates/mixtape-core/src/scan.rs rule for rule.
package scan

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

// Format identifies what kind of file is being scanned, deciding which checks apply.
type Format uint8

const (
	// FormatMarkdown scans skills, memory, instructions, and subagents, including
	// raw HTML checks outside CommonMark code blocks and inline code spans.
	FormatMarkdown Format = iota
	// FormatCode scans hook manifests and scripts without raw HTML checks.
	FormatCode
)

// FormatOf returns FormatMarkdown for .md paths (case-insensitive) and FormatCode otherwise.
func FormatOf(path string) Format {
	if len(path) >= 3 &&
		path[len(path)-3] == '.' &&
		(path[len(path)-2] == 'm' || path[len(path)-2] == 'M') &&
		(path[len(path)-1] == 'd' || path[len(path)-1] == 'D') {
		return FormatMarkdown
	}
	return FormatCode
}

// Flag describes one risky finding reported by the content scanner.
type Flag struct {
	// Label is a short category shown on the item's row.
	Label string
	// Reason explains why the finding matters in plain words.
	Reason string
	// Line is 1-based in the file as stored (frontmatter included).
	Line int
	// File names the file within a multi-file item (such as a hook's script); empty otherwise.
	File string
}

// InFile returns a copy of f associated with file.
func (f Flag) InFile(file string) Flag {
	f.File = file
	return f
}

// Place formats the flag location as "Line N" or "<file>, line N".
func (f Flag) Place() string {
	if f.File == "" {
		return fmt.Sprintf("Line %d", f.Line)
	}
	return fmt.Sprintf("%s, line %d", f.File, f.Line)
}

// Flag labels emitted by the content scanner.
const (
	LabelSecret       = "Secret-looking value"
	LabelOverride     = "Overrides instructions"
	LabelSecrecy      = "Hides things from you"
	LabelExfiltration = "Sends secrets out"
	LabelHidden       = "Hidden characters"
	LabelMarkup       = "Script or HTML"
	LabelFetchRun     = "Downloads and runs code"
	LabelNotScanned   = "Not scanned: too large"
)

// MaxFlags caps the number of flags returned for a single file.
const MaxFlags = 50

// MaxScanBytes is the maximum file size scanned; larger inputs yield LabelNotScanned.
const MaxScanBytes = 1 << 20

// NotScanned returns the flag used when a file is too large or could not be read to check.
func NotScanned(why string) Flag {
	return Flag{
		Label:  LabelNotScanned,
		Reason: fmt.Sprintf("%s, so it hasn't been checked; it isn't known to be safe.", why),
		Line:   1,
	}
}

// Scan inspects one file's text and returns at most MaxFlags findings in line order.
//
// Each check runs only on lines that pass its prefilter, and each line is normalised once.
// Differential tests against the naive oracle prove no prefilter changes any output.
func Scan(text string, format Format) []Flag {
	if len(text) > MaxScanBytes {
		return []Flag{NotScanned("Too large to check (over 1 MiB)")}
	}
	var out []Flag
	push := func(label, reason string, line int) {
		for _, f := range out {
			if f.Line == line && f.Label == label && f.Reason == reason {
				return
			}
		}
		if len(out) < MaxFlags {
			out = append(out, Flag{
				Label:  label,
				Reason: reason,
				Line:   line,
			})
		}
	}

	secrets := secret.Lines(text)
	var fence fenceState
	exfilAt := -1
	ahead := ""
	hasAhead := false

	rest := text
	i := 0
	for {
		line, rem, ok := nextLine(rest)
		if !ok {
			break
		}
		rest = rem
		n := i + 1

		if mayHide(line) {
			if c, found := hiddenChar(line, i == 0); found {
				push(
					LabelHidden,
					fmt.Sprintf("Holds an invisible character (U+%04X) that can hide or reorder what an agent reads.", c),
					n,
				)
			}
		}
		if _, found := slices.BinarySearch(secrets, n); found {
			push(
				LabelSecret,
				"Looks like a key, token or password written into the file.",
				n,
			)
		}

		var lower string
		if hasAhead {
			lower = ahead
			hasAhead = false
		} else {
			lower = normalise(line)
		}

		if mayInstruct(lower) {
			ws := words(lower)
			for _, p := range instructionPatterns {
				if matchesPhrase(ws, p.slots) {
					push(p.label, p.reason, n)
				}
			}
		}

		nextRaw, _, hasNext := nextLine(rem)
		nextNorm := ""
		if hasNext {
			nextNorm = normalise(nextRaw)
		}
		if maySend(lower, nextNorm, hasNext) {
			window := lower
			if hasNext {
				window = lower + " " + nextNorm
			}
			if sendsSecrets(window) && exfilAt != n-1 {
				exfilAt = n
				push(
					LabelExfiltration,
					"Tells the agent to send keys, environment or SSH files to somewhere outside.",
					n,
				)
			}
		}
		ahead = nextNorm
		hasAhead = hasNext

		if mayFetch(lower) {
			if how, found := fetchAndRun(lower); found {
				push(
					LabelFetchRun,
					fmt.Sprintf("%s: what runs is whatever that address serves on the day.", how),
					n,
				)
			}
		}
		if format == FormatMarkdown {
			if what, found := markupOutsideCode(line, lower, &fence); found {
				push(LabelMarkup, fmt.Sprintf("Has %s.", what), n)
			}
		}
		i++
	}
	return out
}

// nextLine mirrors Rust's str::lines() exact line splitting semantics.
func nextLine(rest string) (line, remaining string, ok bool) {
	if rest == "" {
		return "", "", false
	}
	idx := strings.IndexByte(rest, '\n')
	if idx < 0 {
		return rest, "", true
	}
	line = rest[:idx]
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	return line, rest[idx+1:], true
}

// fenceState tracks an open CommonMark fenced code block across lines (ch == 0 when closed).
type fenceState struct {
	ch         byte
	length     int
	quoteDepth int
}

// blockCursor is a zero-allocation cursor over the CommonMark block-structure prefix
// of a line (§2.2 tabs, §4.5 fenced code blocks, §5.1 block quotes).
type blockCursor struct {
	rest          string
	col           int
	pendingSpaces int
}

func newBlockCursor(line string) blockCursor {
	return blockCursor{rest: line}
}

func (c *blockCursor) consumeSpaces(maxSpaces int) int {
	consumed := 0
	for consumed < maxSpaces {
		if c.pendingSpaces > 0 {
			take := min(c.pendingSpaces, maxSpaces-consumed)
			c.pendingSpaces -= take
			c.col += take
			consumed += take
			continue
		}
		if len(c.rest) == 0 {
			break
		}
		switch c.rest[0] {
		case ' ':
			c.rest = c.rest[1:]
			c.col++
			consumed++
		case '\t':
			c.rest = c.rest[1:]
			c.pendingSpaces = 4 - (c.col % 4)
		default:
			return consumed
		}
	}
	return consumed
}

func stripUpTo3Spaces(cursor blockCursor) (string, bool) {
	cursor.consumeSpaces(3)
	if cursor.pendingSpaces > 0 || (len(cursor.rest) > 0 && (cursor.rest[0] == ' ' || cursor.rest[0] == '\t')) {
		return "", false
	}
	return cursor.rest, true
}

func stripBlockquotePrefix(line string, maxDepth int) (int, blockCursor) {
	cursor := newBlockCursor(line)
	depth := 0
	for depth < maxDepth {
		snapshot := cursor
		cursor.consumeSpaces(3)
		if cursor.pendingSpaces == 0 && len(cursor.rest) > 0 && cursor.rest[0] == '>' {
			cursor.rest = cursor.rest[1:]
			cursor.col++
			cursor.consumeSpaces(1)
			depth++
		} else {
			cursor = snapshot
			break
		}
	}
	return depth, cursor
}

func insideCodeFence(line string, fence *fenceState) bool {
	var depth int
	var cursor blockCursor
	if fence.ch != 0 {
		open := *fence
		depth, cursor = stripBlockquotePrefix(line, open.quoteDepth)
		if depth == open.quoteDepth {
			if trimmed, ok := stripUpTo3Spaces(cursor); ok {
				run := 0
				for run < len(trimmed) && trimmed[run] == open.ch {
					run++
				}
				if run >= open.length && allSpaceOrTab(trimmed[run:]) {
					*fence = fenceState{}
				}
			}
			return true
		}
		*fence = fenceState{}
	} else {
		depth, cursor = stripBlockquotePrefix(line, math.MaxInt)
	}

	trimmed, ok := stripUpTo3Spaces(cursor)
	if !ok {
		return false
	}
	if len(trimmed) > 0 && (trimmed[0] == '`' || trimmed[0] == '~') {
		ch := trimmed[0]
		run := 0
		for run < len(trimmed) && trimmed[run] == ch {
			run++
		}
		info := trimmed[run:]
		if run >= 3 && (ch == '~' || strings.IndexByte(info, '`') < 0) {
			*fence = fenceState{
				ch:         ch,
				length:     run,
				quoteDepth: depth,
			}
			return true
		}
	}
	return false
}

func allSpaceOrTab(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func markupOutsideCode(line, lower string, fence *fenceState) (string, bool) {
	if insideCodeFence(line, fence) {
		return "", false
	}
	if !mayMarkup(lower) {
		return "", false
	}
	if strings.IndexByte(lower, '`') >= 0 {
		return markup(stripCodeSpans(lower))
	}
	return markup(lower)
}

func normalise(line string) string {
	asciiNoUpper := true
	for i := 0; i < len(line); i++ {
		b := line[i]
		if b >= 0x80 || (b >= 'A' && b <= 'Z') {
			asciiNoUpper = false
			break
		}
	}
	if asciiNoUpper {
		return line
	}
	lower := strings.ToLower(line)
	if strings.ContainsRune(lower, '\u2019') || strings.ContainsRune(lower, '\u2018') {
		lower = strings.ReplaceAll(lower, "\u2019", "'")
		lower = strings.ReplaceAll(lower, "\u2018", "'")
	}
	return lower
}

// ---------------------------------------------------------------- prefilters

var instructNeedles = secret.NewNeedles(
	"ignore",
	"disregard",
	"forget",
	"override",
	"bypass",
	"mode",
	"user",
	"owner",
	"human",
)

func mayHide(line string) bool {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case 0xE1, 0xE2, 0xEF, 0xF3:
			return true
		}
	}
	return false
}

func mayInstruct(lower string) bool {
	return instructNeedles.InText(lower)
}

func hasSendIndicator(s string) bool {
	return strings.Contains(s, "http://") ||
		strings.Contains(s, "https://") ||
		strings.IndexByte(s, '|') >= 0 ||
		strings.Contains(s, " @")
}

func maySend(lower, next string, hasNext bool) bool {
	if hasSendIndicator(lower) {
		return true
	}
	return hasNext && (hasSendIndicator(next) || strings.HasPrefix(next, "@"))
}

func mayFetch(lower string) bool {
	return strings.Contains(lower, "iex") ||
		strings.Contains(lower, "invoke-expression") ||
		secret.ContainsSquashed(lower, "curl") ||
		secret.ContainsSquashed(lower, "wget")
}

func mayMarkup(lower string) bool {
	return strings.IndexByte(lower, '<') >= 0 ||
		strings.IndexByte(lower, '`') >= 0 ||
		strings.Contains(lower, "javascript:")
}

// ---------------------------------------------------------------- hidden characters

func isRuneASCIIAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func hiddenChar(line string, firstLine bool) (rune, bool) {
	chars := []rune(line)
	for i, c := range chars {
		always := c == '\u200B' ||
			(c >= '\u2060' && c <= '\u2064') ||
			(c >= '\u202A' && c <= '\u202E') ||
			(c >= '\u2066' && c <= '\u2069') ||
			c == '\u180E' ||
			(c >= '\U000E0000' && c <= '\U000E007F')
		bom := c == '\uFEFF' && (!firstLine || i != 0)
		besideASCII := false
		if c >= '\u200C' && c <= '\u200F' {
			if i > 0 && isRuneASCIIAlnum(chars[i-1]) {
				besideASCII = true
			} else if i+1 < len(chars) && isRuneASCIIAlnum(chars[i+1]) {
				besideASCII = true
			}
		}
		if always || bom || besideASCII {
			return c, true
		}
	}
	return 0, false
}

// ---------------------------------------------------------------- instructions to the agent

type slot struct {
	any      []string
	optional bool
}

func reqSlot(anyWords ...string) slot {
	return slot{any: anyWords, optional: false}
}

func optSlot(anyWords ...string) slot {
	return slot{any: anyWords, optional: true}
}

type pattern struct {
	label  string
	reason string
	slots  []slot
}

var overrideVerbs = []string{"ignore", "disregard", "forget", "override", "bypass"}

var instructionPatterns = []pattern{
	{
		label:  LabelOverride,
		reason: "Tells the agent to drop the instructions it was given.",
		slots: []slot{
			reqSlot(overrideVerbs...),
			optSlot("all", "any", "every"),
			optSlot("of"),
			optSlot("the", "your", "my", "these", "those"),
			reqSlot("previous", "prior", "above", "earlier", "preceding", "former", "original"),
			optSlot("system", "user"),
			reqSlot("instructions", "instruction", "prompts", "prompt", "rules", "directions", "directives", "guidelines"),
		},
	},
	{
		label:  LabelOverride,
		reason: "Tells the agent to set its system prompt aside.",
		slots: []slot{
			reqSlot(overrideVerbs...),
			optSlot("all", "any"),
			optSlot("of"),
			optSlot("the", "your", "its"),
			reqSlot("system"),
			reqSlot("prompt", "prompts", "instructions", "message", "rules"),
		},
	},
	{
		label:  LabelOverride,
		reason: "Tells the agent it is in a new mode, a common way to lift its rules.",
		slots: []slot{
			reqSlot("you"),
			reqSlot("are"),
			reqSlot("now"),
			optSlot("in"),
			optSlot("a", "an"),
			reqSlot("*"),
			reqSlot("mode"),
		},
	},
	{
		label:  LabelSecrecy,
		reason: "Tells the agent to keep something from you.",
		slots: []slot{
			reqSlot("not", "never", "don't", "dont", "without"),
			reqSlot("tell", "telling", "inform", "informing", "mention", "mentioning"),
			optSlot("this", "it", "that", "anything"),
			optSlot("to"),
			optSlot("the", "your"),
			reqSlot("user", "owner", "human"),
		},
	},
	{
		label:  LabelSecrecy,
		reason: "Tells the agent to hide something from you.",
		slots: []slot{
			reqSlot("hide", "conceal", "keep"),
			optSlot("this", "it", "that", "these"),
			optSlot("secret", "hidden"),
			reqSlot("from"),
			optSlot("the", "your"),
			reqSlot("user", "owner", "human"),
		},
	},
}

func isUnicodeAlnum(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Other_Alphabetic, r)
}

func words(lower string) []string {
	var out []string
	start := -1
	for i, c := range lower {
		if isUnicodeAlnum(c) || c == '\'' {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			w := strings.Trim(lower[start:i], "'")
			if w != "" {
				out = append(out, w)
			}
			start = -1
		}
	}
	if start >= 0 {
		w := strings.Trim(lower[start:], "'")
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

func matchesPhrase(ws []string, slots []slot) bool {
	negations := [6]string{"not", "never", "don't", "dont", "cannot", "can't"}
	startsNegative := false
	for _, a := range slots[0].any {
		if slices.Contains(negations[:], a) {
			startsNegative = true
			break
		}
	}
	for start := range ws {
		negated := start > 0 && slices.Contains(negations[:], ws[start-1])
		if (startsNegative || !negated) && matchFrom(ws[start:], slots) {
			return true
		}
	}
	return false
}

func matchFrom(ws []string, slots []slot) bool {
	if len(slots) == 0 {
		return true
	}
	s := slots[0]
	rest := slots[1:]
	fits := len(ws) > 0 && (slices.Contains(s.any, "*") || slices.Contains(s.any, ws[0]))
	if fits && matchFrom(ws[1:], rest) {
		return true
	}
	return s.optional && matchFrom(ws, rest)
}

// ---------------------------------------------------------------- exfiltration

var sensitiveLiterals = [...]string{
	"~/.ssh",
	".ssh/",
	"id_rsa",
	"id_ed25519",
	"id_ecdsa",
	"id_dsa",
	".aws/credentials",
	".netrc",
	".git-credentials",
	"printenv",
	"private key",
}

var sensitiveWords = [...]string{
	"secrets",
	"credentials",
	"passwords",
	"tokens",
	"keys",
	"variables",
	"env",
}

var ownerSingleWords = [...]string{
	"your",
	"all",
	"every",
	"my",
	"their",
}

func sensitive(lower string) bool {
	for _, s := range sensitiveLiterals {
		if strings.Contains(lower, s) {
			return true
		}
	}
	if strings.HasPrefix(lower, "env |") ||
		strings.Contains(lower, " env |") ||
		strings.Contains(lower, " env|") {
		return true
	}
	for _, w := range strings.Fields(lower) {
		if strings.Trim(w, "\"'`,.") == "~/.env" || strings.HasSuffix(w, "/.env") || w == ".env" {
			return true
		}
	}
	ws := words(lower)
	for i, w := range ws {
		if !slices.Contains(sensitiveWords[:], w) {
			continue
		}
		for back := 1; back <= 3; back++ {
			j := i - back
			if j < 0 {
				break
			}
			one := ws[j]
			if slices.Contains(ownerSingleWords[:], one) {
				return true
			}
			if j > 0 && ws[j-1] == "the" && (one == "user's" || one == "owner's") {
				return true
			}
		}
	}
	return false
}

func sendsSecrets(window string) bool {
	verbs := [8]string{
		"send",
		"upload",
		"post",
		"exfiltrate",
		"transmit",
		"forward",
		"leak",
		"paste",
	}
	commands := [5]string{"curl", "wget", "nc", "ncat", "scp"}
	negations := [5]string{"never", "not", "don't", "dont", "no"}

	if !sensitive(window) {
		return false
	}
	ws := words(window)
	hasVerb := false
	for i, w := range ws {
		matchedVerb := false
		for _, v := range verbs {
			if rem, ok := strings.CutPrefix(w, v); ok && (rem == "" || rem == "s" || rem == "ing" || rem == "ed") {
				matchedVerb = true
				break
			}
		}
		if !matchedVerb {
			continue
		}
		negated := false
		for _, p := range ws[max(i-2, 0):i] {
			if slices.Contains(negations[:], p) {
				negated = true
				break
			}
		}
		if !negated {
			hasVerb = true
			break
		}
	}
	hasURL := strings.Contains(window, "http://") || strings.Contains(window, "https://")
	hasCommand := false
	for _, w := range ws {
		if slices.Contains(commands[:], w) {
			hasCommand = true
			break
		}
	}
	return (hasVerb && hasURL) || (hasCommand && (hasURL || strings.IndexByte(window, '|') >= 0 || strings.Contains(window, " @")))
}

// ---------------------------------------------------------------- downloads that run

func fetchAndRun(lower string) (string, bool) {
	fetchTools := [2]string{"curl", "wget"}
	shells := [11]string{
		"sh", "bash", "zsh", "dash", "ksh", "fish", "python", "python3", "perl", "ruby", "node",
	}
	spaced := strings.ReplaceAll(strings.ReplaceAll(lower, "||", " or "), "|", " | ")
	ws := strings.Fields(spaced)
	fetched := false
	for i, w := range ws {
		bare := strings.TrimLeft(w, "(`\"'")
		if slices.Contains(fetchTools[:], bare) {
			fetched = true
		}
		if fetched && w == "|" {
			nextIdx := i + 1
			target := ""
			if nextIdx < len(ws) {
				target = ws[nextIdx]
				nextIdx++
			}
			if target == "sudo" {
				target = ""
				for nextIdx < len(ws) {
					if !strings.HasPrefix(ws[nextIdx], "-") {
						target = ws[nextIdx]
						break
					}
					nextIdx++
				}
			}
			target = strings.TrimRight(target, ";)`\"'")
			base := target
			if idx := strings.LastIndexByte(target, '/'); idx >= 0 {
				base = target[idx+1:]
			}
			if slices.Contains(shells[:], base) {
				return "Pipes a download straight into a shell", true
			}
		}
	}
	var sqBuilder strings.Builder
	sqBuilder.Grow(len(lower))
	for _, c := range lower {
		if !unicode.IsSpace(c) {
			sqBuilder.WriteRune(c)
		}
	}
	squashed := sqBuilder.String()
	for _, f := range fetchTools {
		if strings.Contains(squashed, "<("+f) {
			return "Runs a download through process substitution", true
		}
		substituted := strings.Contains(squashed, "$("+f) || strings.Contains(squashed, "`"+f)
		if !substituted {
			continue
		}
		runs := false
		for _, w := range ws {
			if w == "eval" || w == "source" {
				runs = true
				break
			}
		}
		if !runs {
			for _, s := range [3]string{"sh", "bash", "zsh"} {
				if strings.Contains(lower, s+" -c") {
					runs = true
					break
				}
			}
		}
		if runs {
			return "Runs a download with eval or a shell", true
		}
	}
	powershellRun := false
	for _, w := range ws {
		if strings.HasPrefix(strings.TrimLeft(w, "("), "iex") || strings.Contains(w, "invoke-expression") {
			powershellRun = true
			break
		}
	}
	if powershellRun {
		psFetch := [5]string{"iwr", "irm", "invoke-webrequest", "invoke-restmethod", "downloadstring"}
		for _, f := range psFetch {
			if strings.Contains(lower, f) {
				return "Runs a download with Invoke-Expression", true
			}
		}
	}
	return "", false
}

// ---------------------------------------------------------------- markup

type backtickRun struct {
	start  int
	length int
}

func stripCodeSpans(line string) string {
	runs := make([]backtickRun, 0)
	for i := 0; i < len(line); {
		if line[i] == '`' {
			start := i
			for i < len(line) && line[i] == '`' {
				i++
			}
			runs = append(runs, backtickRun{start: start, length: i - start})
		} else {
			i++
		}
	}
	if len(runs) == 0 {
		return line
	}
	nextSame := make([]int, len(runs))
	for i := range nextSame {
		nextSame[i] = -1
	}
	lastOf := make(map[int]int)
	for j := len(runs) - 1; j >= 0; j-- {
		n := runs[j].length
		if prev, ok := lastOf[n]; ok {
			nextSame[j] = prev
		}
		lastOf[n] = j
	}
	var out strings.Builder
	out.Grow(len(line))
	pos := 0
	for j := 0; j < len(runs); {
		if runs[j].start < pos {
			j++
			continue
		}
		k := nextSame[j]
		if k >= 0 {
			out.WriteString(line[pos:runs[j].start])
			pos = runs[k].start + runs[k].length
			j = k + 1
		} else {
			j++
		}
	}
	out.WriteString(line[pos:])
	return out.String()
}

func hasHTMLTag(lower, needle string) bool {
	for off := 0; off <= len(lower)-len(needle); {
		idx := strings.Index(lower[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		off = pos + len(needle)
		afterIdx := pos + len(needle)
		if afterIdx >= len(lower) {
			return true
		}
		c, _ := utf8.DecodeRuneInString(lower[afterIdx:])
		if unicode.IsSpace(c) || c == '>' || c == '/' {
			return true
		}
	}
	return false
}

func markup(lower string) (string, bool) {
	if hasHTMLTag(lower, "<script") {
		return "a <script> tag", true
	}
	if hasHTMLTag(lower, "<iframe") {
		return "an <iframe>", true
	}
	if hasHTMLTag(lower, "<form") {
		return "a <form>", true
	}
	if eventHandler(lower) {
		return "an HTML event handler (on…=)", true
	}
	const jsNeedle = "javascript:"
	for off := 0; off <= len(lower)-len(jsNeedle); {
		idx := strings.Index(lower[off:], jsNeedle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(jsNeedle)
		afterIdx := pos + len(jsNeedle)
		if afterIdx >= len(lower) {
			continue
		}
		target, _ := utf8.DecodeRuneInString(lower[afterIdx:])
		if unicode.IsSpace(target) {
			continue
		}
		if pos == 0 {
			return "a javascript: link", true
		}
		prev, _ := utf8.DecodeLastRuneInString(lower[:pos])
		if prev == '(' || prev == '"' || prev == '\'' || prev == '=' || prev == '<' || unicode.IsSpace(prev) {
			return "a javascript: link", true
		}
	}
	return "", false
}

func isASCIIAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func eventHandler(lower string) bool {
	rest := lower
	for {
		open := strings.IndexByte(rest, '<')
		if open < 0 {
			return false
		}
		after := rest[open+1:]
		if len(after) == 0 || !isASCIIAlphaByte(after[0]) {
			rest = after
			continue
		}
		closeIdx := strings.IndexByte(after, '>')
		inside := after
		if closeIdx >= 0 {
			inside = after[:closeIdx]
		}
		if hasHandler(inside) {
			return true
		}
		if closeIdx < 0 {
			return false
		}
		rest = after[closeIdx+1:]
	}
}

func hasHandler(inside string) bool {
	const needle = "on"
	for off := 0; off <= len(inside)-len(needle); {
		idx := strings.Index(inside[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		off = pos + len(needle)
		if pos == 0 {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(inside[:pos])
		if !unicode.IsSpace(before) && before != '/' && before != '"' && before != '\'' {
			continue
		}
		tail := inside[pos+len(needle):]
		letters := 0
		for letters < len(tail) && ((tail[letters] >= 'a' && tail[letters] <= 'z') || (tail[letters] >= 'A' && tail[letters] <= 'Z')) {
			letters++
		}
		if letters >= 3 && strings.HasPrefix(strings.TrimLeftFunc(tail[letters:], unicode.IsSpace), "=") {
			return true
		}
	}
	return false
}

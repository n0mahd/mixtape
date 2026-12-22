package board

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

const maxClassifyInputBytes = 32 * 1024

var decisionPhrases = [...]string{
	"which option", "which approach", "which one",
	"should i", "shall i", "would you like", "do you want",
	"let me know if", "let me know which", "let me know how",
	"confirm if", "please confirm", "proceed?", "ready to proceed",
	"waiting on you", "your call",
	"option a / b", "option a/b", "option 1 / 2", "option 1/2",
}

var questionCues = [...]string{
	"you", "your", "should i", "shall i", "which", "want me",
	"prefer", "proceed", "confirm", "pick", "choose", "option",
}

// AssistantQuestion is a classified direct question or decision prompt extracted
// from an assistant turn.
type AssistantQuestion struct {
	Headline       string   `json:"headline"`
	ContextSnippet string   `json:"context_snippet"`
	Choices        []string `json:"choices"`
}

// UnixSecsToISO8601 formats Unix seconds as YYYY-MM-DDTHH:MM:SS.000Z.
func UnixSecsToISO8601(secs uint64) string {
	return kernel.FormatUTCSecsMillis(secs, 0)
}

func trimNonEmpty(raw *string) (string, bool) {
	if raw == nil {
		return "", false
	}
	t := strings.TrimSpace(*raw)
	if t == "" {
		return "", false
	}
	return t, true
}

// IsThreadSettled implements T3 Code's exact settled precedence rules:
//   - settledOverride == "settled" -> true
//   - settledOverride == "unsettled" -> false
//   - otherwise settled iff settledAt is non-empty AND unsettledAt is not strictly newer.
func IsThreadSettled(settledOverride, settledAt, unsettledAt *string) bool {
	if ov, ok := trimNonEmpty(settledOverride); ok {
		if ov == "settled" {
			return true
		}
		if ov == "unsettled" {
			return false
		}
	}
	sa, hasSA := trimNonEmpty(settledAt)
	if !hasSA {
		return false
	}
	ua, hasUA := trimNonEmpty(unsettledAt)
	if !hasUA {
		return true
	}
	return compareISOTimestamps(ua, sa) <= 0
}

// IsThreadUnsettled returns true when a T3 thread is explicitly marked unsettled.
func IsThreadUnsettled(settledOverride, settledAt, unsettledAt *string) bool {
	if IsThreadSettled(settledOverride, settledAt, unsettledAt) {
		return false
	}
	if ov, ok := trimNonEmpty(settledOverride); ok && ov == "unsettled" {
		return true
	}
	ua, hasUA := trimNonEmpty(unsettledAt)
	if !hasUA {
		return false
	}
	sa, hasSA := trimNonEmpty(settledAt)
	if !hasSA {
		return true
	}
	return compareISOTimestamps(ua, sa) > 0
}

// IsActivelySnoozed returns true when snoozedUntil parses as a valid RFC 3339 timestamp
// strictly greater than nowISO. Expired, empty, or malformed snoozes return false.
func IsActivelySnoozed(snoozedUntil *string, nowISO string) bool {
	snooze, ok := trimNonEmpty(snoozedUntil)
	if !ok {
		return false
	}
	ss, sn, okS := parseISO8601UTC(snooze)
	if !okS {
		return false
	}
	ns, nn, okN := parseISO8601UTC(strings.TrimSpace(nowISO))
	if !okN {
		return snooze > strings.TrimSpace(nowISO)
	}
	return compareUTCTime(ss, sn, ns, nn) > 0
}

func compareUTCTime(s1, n1, s2, n2 int64) int {
	if c := cmp.Compare(s1, s2); c != 0 {
		return c
	}
	return cmp.Compare(n1, n2)
}

func compareISOTimestamps(a, b string) int {
	s1, n1, ok1 := parseISO8601UTC(a)
	s2, n2, ok2 := parseISO8601UTC(b)
	if ok1 && ok2 {
		return compareUTCTime(s1, n1, s2, n2)
	}
	return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
}

func parseISO8601UTC(raw string) (secs, nanos int64, ok bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 20 {
		return 0, 0, false
	}
	for i := range len(s) {
		if s[i] >= 0x80 {
			return 0, 0, false
		}
	}
	if s[4] != '-' || s[7] != '-' ||
		(s[10] != 'T' && s[10] != 't' && s[10] != ' ') ||
		s[13] != ':' || s[16] != ':' {
		return 0, 0, false
	}
	year, ok1 := parseASCIIInt(s[0:4])
	month, ok2 := parseASCIIInt(s[5:7])
	day, ok3 := parseASCIIInt(s[8:10])
	hour, ok4 := parseASCIIInt(s[11:13])
	minute, ok5 := parseASCIIInt(s[14:16])
	rawSec, ok6 := parseASCIIInt(s[17:19])
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
		return 0, 0, false
	}
	if month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) ||
		hour < 0 || hour > 23 || minute < 0 || minute > 59 || rawSec < 0 || rawSec > 60 {
		return 0, 0, false
	}
	second := min(rawSec, 59)

	idx := 19
	var fracNS int64
	if idx < len(s) && s[idx] == '.' {
		idx++
		fracStart := idx
		scale := int64(100_000_000)
		for idx < len(s) && s[idx] >= '0' && s[idx] <= '9' {
			if scale > 0 {
				fracNS += int64(s[idx]-'0') * scale
				scale /= 10
			}
			idx++
		}
		if idx == fracStart {
			return 0, 0, false
		}
	}

	tz := s[idx:]
	var offsetSecs int64
	switch {
	case tz == "Z" || tz == "z":
		offsetSecs = 0
	case len(tz) == 6 && (tz[0] == '+' || tz[0] == '-') && tz[3] == ':':
		oh, okH := parseASCIIInt(tz[1:3])
		om, okM := parseASCIIInt(tz[4:6])
		if !okH || !okM || oh > 23 || om > 59 {
			return 0, 0, false
		}
		mag := oh*3600 + om*60
		if tz[0] == '-' {
			offsetSecs = -mag
		} else {
			offsetSecs = mag
		}
	case len(tz) == 5 && (tz[0] == '+' || tz[0] == '-'):
		oh, okH := parseASCIIInt(tz[1:3])
		om, okM := parseASCIIInt(tz[3:5])
		if !okH || !okM || oh > 23 || om > 59 {
			return 0, 0, false
		}
		mag := oh*3600 + om*60
		if tz[0] == '-' {
			offsetSecs = -mag
		} else {
			offsetSecs = mag
		}
	default:
		return 0, 0, false
	}

	days := daysFromCivil(year, month, day)
	totalSecs := days*86400 + hour*3600 + minute*60 + second - offsetSecs
	return totalSecs, fracNS, true
}

func parseASCIIInt(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	var val int64
	for i := range len(s) {
		b := s[i]
		if b < '0' || b > '9' {
			return 0, false
		}
		val = val*10 + int64(b-'0')
	}
	return val, true
}

func daysInMonth(year, month int64) int64 {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	default:
		return 0
	}
}

func daysFromCivil(year, month, day int64) int64 {
	y := year
	if month <= 2 {
		y--
	}
	era := y / 400
	if y%400 < 0 {
		era--
	}
	yoe := y - era*400
	m := month
	if m > 2 {
		m -= 3
	} else {
		m += 9
	}
	doy := (153*m+2)/5 + day - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// ThreadIsQuestionCandidate returns true when a thread is eligible for assistant-turn
// question classification: Completed, unsettled, and not actively snoozed.
func ThreadIsQuestionCandidate(status ThreadStatus, unsettled bool, snoozedUntil *string, nowISO string) bool {
	return status == ThreadCompleted && unsettled && !IsActivelySnoozed(snoozedUntil, nowISO)
}

// NeedsYouPriority returns the urgency rank for sorting "Needs you" items (higher = more urgent).
func NeedsYouPriority(kind BlockerKind) uint8 {
	switch kind {
	case BlockerApprovalRequest:
		return 100
	case BlockerSecretRequest:
		return 95
	case BlockerUserInputRequest:
		return 90
	case BlockerLinkRequest:
		return 85
	case BlockerWorkflowWait:
		return 70
	case BlockerBoardMdWaiting:
		return 50
	case BlockerAssistantQuestion:
		return 30
	}
	return 0
}

type paragraph struct {
	lines []string
	text  string
}

// ClassifyAssistantTurn deterministically determines whether an assistant turn is asking
// the owner a direct question or decision, ignoring fenced code, blockquotes, inline code,
// and URL query strings.
func ClassifyAssistantTurn(text string) (*AssistantQuestion, bool) {
	tail, initialFence := boundTailWithFence(text)
	paragraphs := visibleParagraphs(tail, initialFence)
	if len(paragraphs) == 0 {
		return nil, false
	}
	last := paragraphs[len(paragraphs)-1]

	var trailing []paragraph
	if len(paragraphs) >= 2 && (isOptionListParagraph(last) || hasChoicesDirective(last)) {
		trailing = []paragraph{paragraphs[len(paragraphs)-2], last}
	} else {
		trailing = []paragraph{last}
	}

	parts := make([]string, len(trailing))
	for i, p := range trailing {
		parts[i] = p.text
	}
	combinedRaw := strings.Join(parts, "\n\n")
	cleanedCombined, explicitChoices := ExtractInlineChoices(combinedRaw)
	cleanedPrompt, _ := ExtractInlineChoices(trailing[0].text)

	hasExplicitChoices := len(explicitChoices) > 0
	qSent, hasQ := findDirectQuestionSentence(cleanedCombined)
	if !hasQ {
		qSent, hasQ = findDirectQuestionSentence(cleanedPrompt)
	}
	hasDecision := containsDecisionPhrase(cleanedCombined) || containsDecisionPhrase(cleanedPrompt)
	if !hasExplicitChoices && !hasQ && !hasDecision {
		return nil, false
	}

	choices := explicitChoices
	if len(choices) == 0 {
		choices = extractStructuredChoices(trailing)
	}
	if len(choices) > MaxChoices {
		choices = choices[:MaxChoices]
	}
	keptChoices := choices[:0]
	for _, c := range choices {
		c = TruncateUTF8(RedactText(c), MaxChoiceBytes)
		if strings.TrimSpace(c) != "" {
			keptChoices = append(keptChoices, c)
		}
	}

	rawHeadline := qSent
	if !hasQ {
		if ds, ok := pickDecisionSentence(cleanedPrompt); ok {
			rawHeadline = ds
		} else if ds, ok := pickDecisionSentence(cleanedCombined); ok {
			rawHeadline = ds
		} else {
			rawHeadline = cleanedPrompt
		}
	}
	headline := strings.TrimSpace(TruncateUTF8(RedactText(stripMarkdownNoise(rawHeadline)), MaxHeadlineBytes))
	if headline == "" {
		return nil, false
	}
	snippet := strings.TrimSpace(TruncateUTF8(RedactText(cleanedCombined), MaxSnippetBytes))
	return &AssistantQuestion{
		Headline:       headline,
		ContextSnippet: snippet,
		Choices:        keptChoices,
	}, true
}

func boundTailWithFence(text string) (string, fenceInfo) {
	if len(text) <= maxClassifyInputBytes {
		return text, fenceInfo{}
	}
	start := len(text) - maxClassifyInputBytes
	boundary := start
	for boundary < len(text) && !utf8.RuneStart(text[boundary]) {
		boundary++
	}
	tailOffset := boundary
	if nl := strings.IndexByte(text[boundary:], '\n'); nl >= 0 {
		tailOffset = boundary + nl + 1
	}
	var fence fenceInfo
	for _, line := range splitLines(text[:tailOffset]) {
		advanceFence(&fence, line)
	}
	return text[tailOffset:], fence
}

func visibleParagraphs(text string, initialFence fenceInfo) []paragraph {
	var paragraphs []paragraph
	var curLines []string
	fence := initialFence

	flush := func() {
		if len(curLines) > 0 {
			paragraphs = append(paragraphs, paragraph{
				lines: curLines,
				text:  strings.Join(curLines, "\n"),
			})
			curLines = nil
		}
	}

	for _, line := range splitLines(text) {
		wasOpen := fence.open
		if advanceFence(&fence, line) {
			if !wasOpen {
				flush()
			}
			continue
		}
		if fence.open {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ">") {
			flush()
			continue
		}
		curLines = append(curLines, trimmed)
	}
	flush()
	return paragraphs
}

func hasChoicesDirective(p paragraph) bool {
	return strings.Contains(strings.ToLower(p.text), "[choices:")
}

func isOptionListParagraph(p paragraph) bool {
	if len(p.lines) < 2 {
		return false
	}
	for _, l := range p.lines {
		if _, ok := parseListOptionLabel(l); !ok {
			return false
		}
	}
	return true
}

func containsDecisionPhrase(text string) bool {
	plain := strings.ToLower(stripInlineCodeAndURLs(text))
	for _, phrase := range decisionPhrases {
		if strings.Contains(plain, phrase) {
			return true
		}
	}
	return false
}

func stripInlineCodeAndURLs(text string) string {
	var noCode strings.Builder
	noCode.Grow(len(text))
	inCode := false
	for _, r := range text {
		if r == '`' {
			inCode = !inCode
			noCode.WriteByte(' ')
		} else if !inCode {
			noCode.WriteRune(r)
		}
	}

	var out strings.Builder
	rest := noCode.String()
	out.Grow(len(rest))
	for {
		pos := findNextHTTPURL(rest)
		if pos < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:pos])
		out.WriteString("[url]")
		after := rest[pos:]
		end := strings.IndexFunc(after, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune(`)]>"'`+"`", r)
		})
		if end < 0 {
			rest = ""
		} else {
			rest = after[end:]
		}
	}
	return out.String()
}

func findNextHTTPURL(s string) int {
	a := strings.Index(s, "https://")
	b := strings.Index(s, "http://")
	switch {
	case a >= 0 && b >= 0:
		return min(a, b)
	case a >= 0:
		return a
	default:
		return b
	}
}

func findDirectQuestionSentence(text string) (string, bool) {
	plain := stripInlineCodeAndURLs(text)
	sentences := splitSentences(plain)
	if len(sentences) == 0 {
		return "", false
	}
	lastIdx := len(sentences) - 1
	for idx := lastIdx; idx >= 0; idx-- {
		trimmed := strings.TrimRight(sentences[idx], "\"')]*_ ")
		if !strings.HasSuffix(trimmed, "?") {
			continue
		}
		hasLetter := false
		for _, r := range trimmed {
			if unicode.IsLetter(r) {
				hasLetter = true
				break
			}
		}
		if !hasLetter {
			continue
		}
		if idx == lastIdx {
			return trimmed, true
		}
		lower := strings.ToLower(trimmed)
		for _, cue := range questionCues {
			if containsWordOrPhrase(lower, cue) {
				return trimmed, true
			}
		}
	}
	return "", false
}

func containsWordOrPhrase(haystack, needle string) bool {
	offset := 0
	for offset < len(haystack) {
		rel := strings.Index(haystack[offset:], needle)
		if rel < 0 {
			return false
		}
		start := offset + rel
		end := start + len(needle)
		leftOK := true
		if start > 0 {
			r, _ := utf8.DecodeLastRuneInString(haystack[:start])
			leftOK = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		rightOK := true
		if end < len(haystack) {
			r, _ := utf8.DecodeRuneInString(haystack[end:])
			rightOK = !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		if leftOK && rightOK {
			return true
		}
		offset = end
	}
	return false
}

func pickDecisionSentence(text string) (string, bool) {
	plain := stripInlineCodeAndURLs(text)
	sentences := splitSentences(plain)
	for i := len(sentences) - 1; i >= 0; i-- {
		lower := strings.ToLower(sentences[i])
		for _, p := range decisionPhrases {
			if strings.Contains(lower, p) {
				return sentences[i], true
			}
		}
	}
	return "", false
}

func splitSentences(text string) []string {
	out := make([]string, 0)
	var cur strings.Builder
	runes := []rune(text)
	for idx, r := range runes {
		cur.WriteRune(r)
		isEnd := r == '?' || r == '!' || (r == '.' && (idx+1 >= len(runes) || unicode.IsSpace(runes[idx+1])))
		if isEnd {
			trimmed := collapseSpaces(strings.TrimSpace(cur.String()))
			if trimmed != "" {
				out = append(out, trimmed)
			}
			cur.Reset()
		}
	}
	if tail := collapseSpaces(strings.TrimSpace(cur.String())); tail != "" {
		out = append(out, tail)
	}
	return out
}

func extractStructuredChoices(blocks []paragraph) []string {
	var listChoices []string
	for _, block := range blocks {
		for _, line := range block.lines {
			if label, ok := parseListOptionLabel(line); ok && !slices.Contains(listChoices, label) {
				listChoices = append(listChoices, label)
				if len(listChoices) >= MaxChoices {
					return listChoices
				}
			}
		}
	}
	if len(listChoices) >= 2 {
		return listChoices
	}
	parts := make([]string, len(blocks))
	for i, b := range blocks {
		parts[i] = b.text
	}
	return extractInlineOptionLetters(strings.Join(parts, " "))
}

func parseListOptionLabel(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	var rest string
	if r, ok := strings.CutPrefix(trimmed, "- "); ok {
		rest = strings.TrimSpace(r)
	} else if r, ok := strings.CutPrefix(trimmed, "* "); ok {
		rest = strings.TrimSpace(r)
	} else {
		digits := 0
		for digits < len(trimmed) && trimmed[digits] >= '0' && trimmed[digits] <= '9' {
			digits++
		}
		if digits == 0 || digits > 2 {
			return "", false
		}
		after := trimmed[digits:]
		if r, ok := strings.CutPrefix(after, ". "); ok {
			rest = strings.TrimSpace(r)
		} else if r, ok := strings.CutPrefix(after, ") "); ok {
			rest = strings.TrimSpace(r)
		} else {
			return "", false
		}
	}

	if afterBold, ok := strings.CutPrefix(rest, "**"); ok {
		if end := strings.Index(afterBold, "**"); end >= 0 {
			label := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(afterBold[:end]), ":"))
			if label != "" && len(label) <= 80 {
				return label, true
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(rest), "option ") {
		label := rest
		if idx := strings.IndexAny(rest, ":—–"); idx >= 0 {
			label = rest[:idx]
		}
		label = strings.TrimSpace(label)
		if label != "" && len(label) <= 80 {
			return label, true
		}
	}
	return "", false
}

func extractInlineOptionLetters(text string) []string {
	lower := strings.ToLower(text)
	start := strings.Index(lower, "option ")
	if start < 0 {
		return nil
	}
	slice := text[start:]
	segment := slice
	if idx := strings.IndexAny(slice, "?.!\n—"); idx >= 0 {
		segment = slice[:idx]
	}
	if !strings.Contains(segment, "/") {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(segment, "/") {
		if len(out) >= MaxChoices {
			break
		}
		clean := strings.Trim(strings.TrimSpace(part), "*_`(),:")
		lowerPart := strings.ToLower(clean)
		token := ""
		if rest, ok := strings.CutPrefix(lowerPart, "option "); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				token = fields[0]
			}
		} else {
			fields := strings.Fields(clean)
			if len(fields) > 0 {
				token = fields[0]
			}
		}
		if len(token) == 1 && ((token[0] >= 'a' && token[0] <= 'z') || (token[0] >= 'A' && token[0] <= 'Z') || (token[0] >= '0' && token[0] <= '9')) {
			label := "Option " + strings.ToUpper(token)
			if !slices.Contains(out, label) {
				out = append(out, label)
			}
		}
	}
	if len(out) >= 2 {
		return out
	}
	return nil
}

func stripMarkdownNoise(s string) string {
	cleaned := strings.ReplaceAll(strings.ReplaceAll(s, "**", ""), "__", "")
	return collapseSpaces(strings.TrimSpace(cleaned))
}

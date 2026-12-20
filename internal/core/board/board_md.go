package board

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// WaitingOnYouItem is one bullet parsed from `## Waiting on You` in `.t3-project/board.md`.
type WaitingOnYouItem struct {
	Headline string   `json:"headline"`
	Detail   *string  `json:"detail,omitempty"`
	Choices  []string `json:"choices"`
}

// ParsedMarkdown holds structured sections parsed from `.t3-project/board.md`.
type ParsedMarkdown struct {
	WaitingOnYou []WaitingOnYouItem `json:"waiting_on_you"`
	Workstreams  []Workstream       `json:"workstreams"`
	RecentDone   []DoneItem         `json:"recent_done"`
}

// Sanitize redacts secrets from all parsed fields and enforces strict bounds.
func (p *ParsedMarkdown) Sanitize() {
	if len(p.WaitingOnYou) > MaxNeeds {
		p.WaitingOnYou = p.WaitingOnYou[:MaxNeeds]
	}
	keptWaiting := p.WaitingOnYou[:0]
	for _, item := range p.WaitingOnYou {
		item.Headline = redactAndCap(item.Headline, MaxHeadlineBytes)
		item.Detail = redactOptAndCap(item.Detail, MaxSnippetBytes)
		if len(item.Choices) > MaxChoices {
			item.Choices = item.Choices[:MaxChoices]
		}
		keptChoices := item.Choices[:0]
		for _, c := range item.Choices {
			c = redactAndCap(c, MaxChoiceBytes)
			if strings.TrimSpace(c) != "" {
				keptChoices = append(keptChoices, c)
			}
		}
		item.Choices = keptChoices
		if strings.TrimSpace(item.Headline) != "" {
			keptWaiting = append(keptWaiting, item)
		}
	}
	p.WaitingOnYou = keptWaiting

	if len(p.Workstreams) > MaxWorkstreams {
		p.Workstreams = p.Workstreams[:MaxWorkstreams]
	}
	for i := range p.Workstreams {
		sanitizeWorkstream(&p.Workstreams[i])
	}
	if len(p.RecentDone) > MaxRecentDone {
		p.RecentDone = p.RecentDone[:MaxRecentDone]
	}
	for i := range p.RecentDone {
		sanitizeDoneItem(&p.RecentDone[i])
	}
}

type mdSection uint8

const (
	secNone mdSection = iota
	secWaitingOnYou
	secWorking
	secReadyForReview
	secMergedAwaitingDeploy
	secBlocked
	secDone
	secOther
)

type fenceInfo struct {
	open  bool
	ch    byte
	count int
}

// ParseMarkdown deterministically parses `.t3-project/board.md` without regex.
// Honors Merged != Done: rows under `## Merged (Awaiting Live Deploy)` map to
// WorkstreamMergedAwaitingDeploy and never enter RecentDone.
func ParseMarkdown(markdown string) ParsedMarkdown {
	var out ParsedMarkdown
	lines := splitLines(markdown)
	section := secNone
	var fence fenceInfo

	for i := 0; i < len(lines); {
		line := lines[i]
		if advanceFence(&fence, line) || fence.open {
			i++
			continue
		}
		if heading, ok := parseH2Heading(line); ok {
			section = classifySection(heading)
			i++
			continue
		}
		switch section {
		case secWaitingOnYou:
			if bullet, nextI, ok := consumeBullet(lines, i); ok {
				if item, okItem := parseWaitingBullet(bullet); okItem && len(out.WaitingOnYou) < MaxNeeds {
					out.WaitingOnYou = append(out.WaitingOnYou, item)
				}
				i = nextI
				continue
			}
		case secWorking, secReadyForReview, secMergedAwaitingDeploy, secBlocked, secDone:
			if i+1 < len(lines) && isTableHeader(lines[i], lines[i+1]) {
				rawHeaders := splitTableRow(lines[i])
				headers := make([]string, len(rawHeaders))
				for idx, h := range rawHeaders {
					headers[idx] = normalizeHeader(h)
				}
				i += 2
				for i < len(lines) {
					rowLine := lines[i]
					trimmed := strings.TrimSpace(rowLine)
					_, isH2 := parseH2Heading(rowLine)
					_, isFence := fenceMarker(rowLine)
					if trimmed == "" || isH2 || isFence || !strings.Contains(trimmed, "|") {
						break
					}
					cells := splitTableRow(rowLine)
					pushTableRow(section, headers, cells, &out)
					i++
				}
				continue
			}
		case secNone, secOther:
		}
		i++
	}
	return out
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}

func extractInlineChoices(text string) (string, []string) {
	var cleaned strings.Builder
	var choices []string
	pos := 0
	for pos < len(text) {
		rest := text[pos:]
		relStart := findChoicesTag(rest)
		if relStart < 0 {
			cleaned.WriteString(rest)
			break
		}
		tagStart := pos + relStart
		afterPrefix := text[tagStart+len("[choices:"):]
		relEnd := strings.IndexByte(afterPrefix, ']')
		if relEnd < 0 {
			cleaned.WriteString(rest)
			break
		}
		cleaned.WriteString(text[pos:tagStart])
		inside := afterPrefix[:relEnd]
		for raw := range strings.SplitSeq(inside, "|") {
			if len(choices) >= MaxChoices {
				break
			}
			label := strings.TrimSpace(TruncateUTF8(collapseSpaces(strings.TrimSpace(raw)), MaxChoiceBytes))
			if label != "" && !slices.Contains(choices, label) {
				choices = append(choices, label)
			}
		}
		pos = tagStart + len("[choices:") + relEnd + 1
	}
	return collapseSpaces(strings.TrimSpace(cleaned.String())), choices
}

func findChoicesTag(haystack string) int {
	const needle = "[choices:"
	if len(haystack) < len(needle) {
		return -1
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		if strings.EqualFold(haystack[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

func fenceMarker(line string) (fenceInfo, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if trimmed == "" {
		return fenceInfo{}, false
	}
	first := trimmed[0]
	if first != '`' && first != '~' {
		return fenceInfo{}, false
	}
	count := 0
	for count < len(trimmed) && trimmed[count] == first {
		count++
	}
	if count < 3 {
		return fenceInfo{}, false
	}
	return fenceInfo{open: true, ch: first, count: count}, true
}

func advanceFence(current *fenceInfo, line string) bool {
	if current == nil {
		return false
	}
	marker, ok := fenceMarker(line)
	if !ok {
		return false
	}
	if !current.open {
		*current = marker
		return true
	}
	if marker.ch == current.ch && marker.count >= current.count {
		trimmed := strings.TrimSpace(line)
		allSame := true
		for i := range len(trimmed) {
			if trimmed[i] != marker.ch {
				allSame = false
				break
			}
		}
		if allSame {
			*current = fenceInfo{}
			return true
		}
	}
	return false
}

func parseH2Heading(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(trimmed, "##")
	if !ok || (!strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\t")) {
		return "", false
	}
	cleaned := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest), "#"))
	return cleaned, true
}

func classifySection(heading string) mdSection {
	norm := strings.ToLower(strings.Trim(heading, "*_` "))
	switch {
	case strings.HasPrefix(norm, "waiting on you"),
		strings.HasPrefix(norm, "waiting on owner"),
		strings.HasPrefix(norm, "needs you"):
		return secWaitingOnYou
	case strings.HasPrefix(norm, "working"):
		return secWorking
	case strings.HasPrefix(norm, "ready for review"):
		return secReadyForReview
	case strings.HasPrefix(norm, "merged"):
		return secMergedAwaitingDeploy
	case strings.HasPrefix(norm, "blocked"):
		return secBlocked
	case strings.HasPrefix(norm, "done"):
		return secDone
	default:
		return secOther
	}
}

func consumeBullet(lines []string, start int) (string, int, bool) {
	line := lines[start]
	trimmed := strings.TrimLeft(line, " \t")
	if len(line)-len(trimmed) > 2 {
		return "", start, false
	}
	body, ok := strings.CutPrefix(trimmed, "- ")
	if !ok {
		body, ok = strings.CutPrefix(trimmed, "* ")
	}
	if !ok {
		return "", start, false
	}
	combined := strings.TrimSpace(body)
	i := start + 1
	for i < len(lines) {
		next := lines[i]
		nextTrimmed := strings.TrimSpace(next)
		_, isH2 := parseH2Heading(next)
		_, isFence := fenceMarker(next)
		if nextTrimmed == "" || isH2 || isFence {
			break
		}
		nextLeading := len(next) - len(strings.TrimLeft(next, " \t"))
		if nextLeading >= 2 && !strings.HasPrefix(nextTrimmed, "##") {
			if combined != "" {
				combined += " "
			}
			combined += nextTrimmed
			i++
		} else {
			break
		}
	}
	return combined, i, true
}

func isPlaceholder(s string) bool {
	norm := strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "*_`().")))
	switch norm {
	case "", "-", "—", "–", "none", "none currently", "nothing waiting", "n/a", "tbd":
		return true
	default:
		return false
	}
}

func parseWaitingBullet(raw string) (WaitingOnYouItem, bool) {
	cleaned, choices := extractInlineChoices(raw)
	if isPlaceholder(cleaned) {
		return WaitingOnYouItem{}, false
	}
	headline, detail := splitWaitingHeadline(cleaned)
	headline = strings.TrimSpace(stripOuterEmphasis(headline))
	if isPlaceholder(headline) {
		return WaitingOnYouItem{}, false
	}
	headline = TruncateUTF8(headline, MaxHeadlineBytes)
	var detailPtr *string
	if detail != nil {
		d := TruncateUTF8(collapseSpaces(strings.TrimSpace(*detail)), MaxSnippetBytes)
		if d != "" {
			detailPtr = &d
		}
	}
	return WaitingOnYouItem{
		Headline: headline,
		Detail:   detailPtr,
		Choices:  choices,
	}, true
}

func splitWaitingHeadline(s string) (string, *string) {
	if rest, ok := strings.CutPrefix(s, "**"); ok {
		if end := strings.Index(rest, "**"); end >= 0 {
			title := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest[:end]), ":"))
			after := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(rest[end+2:]), ":—–-"))
			if title != "" {
				if after != "" {
					return title, &after
				}
				return title, nil
			}
		}
	}
	if colon := strings.Index(s, ": "); colon >= 0 {
		left := strings.TrimSpace(s[:colon])
		right := strings.TrimSpace(s[colon+2:])
		if left != "" && !strings.Contains(left, "://") && !strings.HasPrefix(right, "//") && len(left) <= 140 {
			if right != "" {
				return left, &right
			}
			return left, nil
		}
	}
	return s, nil
}

func isTableHeader(header, separator string) bool {
	if !strings.Contains(header, "|") || !strings.Contains(separator, "|") {
		return false
	}
	sepCells := splitTableRow(separator)
	if len(sepCells) == 0 {
		return false
	}
	for _, cell := range sepCells {
		t := strings.TrimSpace(cell)
		if t == "" || !strings.Contains(t, "-") {
			return false
		}
		for _, r := range t {
			if r != '-' && r != ':' && r != ' ' {
				return false
			}
		}
	}
	return true
}

func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	if rest, ok := strings.CutSuffix(s, "|"); ok && !strings.HasSuffix(rest, `\`) {
		s = rest
	}
	var cells []string
	var cur strings.Builder
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\\' && i+1 < len(runes) && runes[i+1] == '|' {
			cur.WriteRune('|')
			i++
		} else if runes[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		} else {
			cur.WriteRune(runes[i])
		}
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func normalizeHeader(h string) string {
	return strings.ToLower(strings.TrimSpace(stripOuterEmphasis(h)))
}

func stripOuterEmphasis(s string) string {
	cur := strings.TrimSpace(s)
	for {
		if inner, ok := strings.CutPrefix(cur, "**"); ok {
			if inner, ok = strings.CutSuffix(inner, "**"); ok {
				cur = strings.TrimSpace(inner)
				continue
			}
		}
		if inner, ok := strings.CutPrefix(cur, "`"); ok {
			if inner, ok = strings.CutSuffix(inner, "`"); ok {
				cur = strings.TrimSpace(inner)
				continue
			}
		}
		break
	}
	return cur
}

func cellByHeader(headers, cells []string, names []string, fallbackIdx int) (string, bool) {
	for pos, h := range headers {
		for _, n := range names {
			if h == n || strings.Contains(h, n) {
				if pos < len(cells) {
					return cells[pos], true
				}
				return "", false
			}
		}
	}
	if fallbackIdx < len(cells) {
		return cells[fallbackIdx], true
	}
	return "", false
}

func cleanOptCell(raw string, ok bool, maxBytes int, stripCode bool) *string {
	if !ok {
		return nil
	}
	trimmed := strings.TrimSpace(raw)
	if isPlaceholder(trimmed) {
		return nil
	}
	val := trimmed
	if stripCode {
		val = stripOuterEmphasis(trimmed)
	}
	s := TruncateUTF8(collapseSpaces(val), maxBytes)
	if s == "" {
		return nil
	}
	return &s
}

func derefOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func pushTableRow(section mdSection, headers, cells []string, out *ParsedMarkdown) {
	idRaw, idOK := cellByHeader(headers, cells, []string{"id"}, 0)
	titleRaw, titleOK := cellByHeader(headers, cells, []string{"task", "title", "item", "workstream"}, 1)
	id := derefOrEmpty(cleanOptCell(idRaw, idOK, MaxHeadlineBytes, true))
	title := derefOrEmpty(cleanOptCell(titleRaw, titleOK, MaxHeadlineBytes, false))
	if id == "" && title == "" {
		return
	}
	switch section {
	case secWorking:
		pushWorkingRow(WorkstreamWorking, id, title, headers, cells, out)
	case secBlocked:
		pushWorkingRow(WorkstreamBlocked, id, title, headers, cells, out)
	case secReadyForReview:
		pushReviewRow(id, title, headers, cells, out)
	case secMergedAwaitingDeploy:
		pushMergedRow(id, title, headers, cells, out)
	case secDone:
		pushDoneRow(id, title, headers, cells, out)
	case secNone, secWaitingOnYou, secOther:
	}
}

func pushWorkingRow(phase WorkstreamPhase, id, title string, headers, cells []string, out *ParsedMarkdown) {
	if len(out.Workstreams) >= MaxWorkstreams {
		return
	}
	ownedRaw, ownedOK := cellByHeader(headers, cells, []string{"owned paths", "paths", "files"}, 2)
	branchRaw, branchOK := cellByHeader(headers, cells, []string{"branch"}, 3)
	threadRaw, threadOK := cellByHeader(headers, cells, []string{"delegate", "thread"}, 4)
	notesRaw, notesOK := cellByHeader(headers, cells, []string{"notes", "status"}, 5)
	notes := cleanOptCell(notesRaw, notesOK, MaxSnippetBytes, false)
	var prNum *uint64
	var prURL *string
	if notes != nil {
		prNum, prURL = ExtractPRRef(*notes)
	}
	out.Workstreams = append(out.Workstreams, Workstream{
		ID:         id,
		Title:      title,
		Phase:      phase,
		OwnedPaths: cleanOptCell(ownedRaw, ownedOK, MaxHeadlineBytes, false),
		Branch:     cleanOptCell(branchRaw, branchOK, MaxHeadlineBytes, true),
		ThreadRef:  cleanOptCell(threadRaw, threadOK, MaxHeadlineBytes, true),
		PRNumber:   prNum,
		PRURL:      prURL,
		Notes:      notes,
	})
}

func pushReviewRow(id, title string, headers, cells []string, out *ParsedMarkdown) {
	if len(out.Workstreams) >= MaxWorkstreams {
		return
	}
	prRaw, prOK := cellByHeader(headers, cells, []string{"pr", "pull request"}, 2)
	var prNum *uint64
	var prURL *string
	if prOK {
		prNum, prURL = ExtractPRRef(prRaw)
	}
	verRaw, verOK := cellByHeader(headers, cells, []string{"verification", "verify"}, 3)
	revRaw, revOK := cellByHeader(headers, cells, []string{"review status", "review", "status"}, 4)
	out.Workstreams = append(out.Workstreams, Workstream{
		ID:           id,
		Title:        title,
		Phase:        WorkstreamReadyForReview,
		PRNumber:     prNum,
		PRURL:        prURL,
		Verification: cleanOptCell(verRaw, verOK, MaxHeadlineBytes, false),
		ReviewStatus: cleanOptCell(revRaw, revOK, MaxHeadlineBytes, false),
	})
}

func pushMergedRow(id, title string, headers, cells []string, out *ParsedMarkdown) {
	if len(out.Workstreams) >= MaxWorkstreams {
		return
	}
	prRaw, prOK := cellByHeader(headers, cells, []string{"pr / commit", "pr", "commit"}, 2)
	var prNum *uint64
	var prURL *string
	if prOK {
		prNum, prURL = ExtractPRRef(prRaw)
	}
	notesRaw, notesOK := cellByHeader(headers, cells, []string{"notes", "deploy", "status"}, 3)
	out.Workstreams = append(out.Workstreams, Workstream{
		ID:       id,
		Title:    title,
		Phase:    WorkstreamMergedAwaitingDeploy,
		PRNumber: prNum,
		PRURL:    prURL,
		Notes:    cleanOptCell(notesRaw, notesOK, MaxSnippetBytes, false),
	})
}

func pushDoneRow(id, title string, headers, cells []string, out *ParsedMarkdown) {
	if len(out.RecentDone) >= MaxRecentDone {
		return
	}
	prRaw, prOK := cellByHeader(headers, cells, []string{"pr / commit", "pr", "commit"}, 2)
	var prNum *uint64
	var prURL *string
	if prOK {
		prNum, prURL = ExtractPRRef(prRaw)
	}
	notesRaw, notesOK := cellByHeader(headers, cells, []string{"notes", "summary", "verification"}, 3)
	compRaw, compOK := cellByHeader(headers, cells, []string{"completed", "date", "when"}, 4)
	out.RecentDone = append(out.RecentDone, DoneItem{
		ID:          id,
		Title:       title,
		PROrCommit:  cleanOptCell(prRaw, prOK, MaxHeadlineBytes, false),
		PRNumber:    prNum,
		PRURL:       prURL,
		Notes:       cleanOptCell(notesRaw, notesOK, MaxSnippetBytes, false),
		CompletedAt: cleanOptCell(compRaw, compOK, MaxHeadlineBytes, true),
	})
}

// ExtractPRRef extracts a pull request number (#N) and GitHub PR URL from a table cell.
func ExtractPRRef(cell string) (*uint64, *string) {
	var prNum *uint64
	var prURL *string

	if start := strings.Index(cell, "https://github.com/"); start >= 0 {
		rest := cell[start:]
		end := strings.IndexFunc(rest, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune(`)]>"',;`+"`", r)
		})
		if end < 0 {
			end = len(rest)
		}
		candidate := rest[:end]
		if afterHost, ok := strings.CutPrefix(candidate, "https://github.com/"); ok {
			parts := strings.Split(afterHost, "/")
			if len(parts) >= 4 && parts[0] != "" && parts[1] != "" && parts[2] == "pull" {
				digitEnd := 0
				for digitEnd < len(parts[3]) && parts[3][digitEnd] >= '0' && parts[3][digitEnd] <= '9' {
					digitEnd++
				}
				if digitEnd > 0 {
					if num, err := strconv.ParseUint(parts[3][:digitEnd], 10, 64); err == nil && num > 0 {
						canonical := "https://github.com/" + parts[0] + "/" + parts[1] + "/pull/" + strconv.FormatUint(num, 10)
						if IsSafeHTTPURL(canonical) {
							n := num
							prNum = &n
							prURL = &canonical
						}
					}
				}
			}
		}
	}

	if prNum == nil {
		for idx := range len(cell) {
			if cell[idx] != '#' {
				continue
			}
			if idx > 0 {
				prev := cell[idx-1]
				if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') {
					continue
				}
			}
			after := cell[idx+1:]
			digitLen := 0
			for digitLen < len(after) && after[digitLen] >= '0' && after[digitLen] <= '9' {
				digitLen++
			}
			if digitLen == 0 {
				continue
			}
			if digitLen < len(after) {
				nb := after[digitLen]
				if (nb >= 'a' && nb <= 'z') || (nb >= 'A' && nb <= 'Z') {
					continue
				}
			}
			if num, err := strconv.ParseUint(after[:digitLen], 10, 64); err == nil && num > 0 {
				n := num
				prNum = &n
				break
			}
		}
	}
	return prNum, prURL
}

func collapseSpaces(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prevSpace && out.Len() > 0 {
				out.WriteByte(' ')
				prevSpace = true
			}
		} else {
			out.WriteRune(r)
			prevSpace = false
		}
	}
	return strings.TrimSuffix(out.String(), " ")
}

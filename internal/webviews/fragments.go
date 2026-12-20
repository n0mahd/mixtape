package webviews

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
)

// FragmentInternalHeader is set on internal GET renders invoked to extract optimistic
// fragments, instructing handlers to leave one-time session notices untouched.
const FragmentInternalHeader = "X-Mixtape-Fragments-Render"

const (
	maxFragmentIDs  = 64
	maxFragmentOpen = 1000
	maxFragmentPage = 16 * 1024 * 1024
)

type openRowsKey struct{}

// WithOpenRows attaches the list of open drawer row keys (`<home>/<name>`) from
// X-Mixtape-Open to a request context so skill lists render those drawers eagerly.
func WithOpenRows(ctx context.Context, rows []string) context.Context {
	return context.WithValue(ctx, openRowsKey{}, rows)
}

// OpenRowsFromContext returns any open drawer row keys attached by WithOpenRows.
func OpenRowsFromContext(ctx context.Context) []string {
	if rows, ok := ctx.Value(openRowsKey{}).([]string); ok {
		return rows
	}
	return nil
}

// FragmentRequest describes what optimistic fragments a client POST requested.
type FragmentRequest struct {
	Page string
	IDs  []string
	Open []string
}

// SafeNext validates that next is a relative local path on this hub, returning "/" otherwise.
// Mirrors crates/mixtape-web/src/auth.rs::safe_next verbatim.
func SafeNext(next string) string {
	if isLocalPath(next) {
		return next
	}
	return "/"
}

func isLocalPath(next string) bool {
	if len(next) == 0 || next[0] != '/' {
		return false
	}
	for i := 0; i < len(next); i++ {
		if !isAllowedPathByte(next[i]) {
			return false
		}
	}
	decoded := make([]byte, 0, len(next))
	for i := 0; i < len(next); {
		if next[i] == '%' {
			if i+3 > len(next) {
				return false
			}
			v, err := strconv.ParseUint(next[i+1:i+3], 16, 8)
			if err != nil {
				return false
			}
			b := byte(v)
			if b < 0x20 || b == 0x7f || b == '\\' || b >= 0x80 {
				return false
			}
			decoded = append(decoded, b)
			i += 3
		} else {
			decoded = append(decoded, next[i])
			i++
		}
	}
	return len(decoded) < 2 || decoded[0] != '/' || decoded[1] != '/'
}

func isAllowedPathByte(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '-', '.', '_', '~', '/', '?', '=', '&', '%', '+', '#', ',', ':', '@', '!', '$', '*', '(', ')':
		return true
	default:
		return false
	}
}

func isPlainFragmentToken(s string) bool {
	if len(s) == 0 || len(s) > 200 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlphaNum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !isAlphaNum && b != '-' && b != '_' && b != '.' && b != '/' {
			return false
		}
	}
	return true
}

// WantedFragments parses X-Mixtape-Page, X-Mixtape-Fragments, and X-Mixtape-Open headers,
// returning false when no valid local page or fragment IDs were requested.
func WantedFragments(h http.Header) (FragmentRequest, bool) {
	page := h.Get("X-Mixtape-Page")
	if page == "" || SafeNext(page) != page {
		return FragmentRequest{}, false
	}
	var ids []string
	for _, tok := range strings.Fields(h.Get("X-Mixtape-Fragments")) {
		if !isPlainFragmentToken(tok) {
			continue
		}
		ids = append(ids, tok)
		if len(ids) >= maxFragmentIDs {
			break
		}
	}
	if len(ids) == 0 {
		return FragmentRequest{}, false
	}
	var open []string
	for _, tok := range strings.Fields(h.Get("X-Mixtape-Open")) {
		if !isPlainFragmentToken(tok) {
			continue
		}
		open = append(open, tok)
		if len(open) >= maxFragmentOpen {
			break
		}
	}
	return FragmentRequest{
		Page: page,
		IDs:  ids,
		Open: open,
	}, true
}

// RenderFragments invokes a GET page handler internally for the requested X-Mixtape-Page
// (forwarding only Cookie, Host, User-Agent, and Tailscale-User-Login plus FragmentInternalHeader)
// and extracts the requested element IDs into a map.
func RenderFragments(ctx context.Context, headers http.Header, handler http.Handler) (map[string]string, bool) {
	wanted, ok := WantedFragments(headers)
	if !ok {
		return nil, false
	}
	req, err := http.NewRequestWithContext(WithOpenRows(ctx, wanted.Open), http.MethodGet, wanted.Page, http.NoBody)
	if err != nil {
		return nil, false
	}
	for _, name := range []string{"Cookie", "Host", "User-Agent", "Tailscale-User-Login"} {
		if vals := headers.Values(name); len(vals) > 0 {
			for _, v := range vals {
				req.Header.Add(name, v)
			}
		}
	}
	if host := headers.Get("Host"); host != "" {
		req.Host = host
	}
	req.Header.Set(FragmentInternalHeader, "1")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code >= 300 {
		return nil, false
	}
	body := rec.Body.Bytes()
	if len(body) > maxFragmentPage {
		return nil, false
	}
	return ExtractFragments(string(bytes.Clone(body)), wanted.IDs), true
}

// ExtractFragments extracts each requested id from rendered HTML, omitting any ID not found.
func ExtractFragments(html string, ids []string) map[string]string {
	found := make(map[string]string, len(ids))
	for _, id := range ids {
		if el, ok := ExtractElement(html, id); ok {
			found[id] = el
		}
	}
	return found
}

var voidHTMLTags = map[string]struct{}{
	"area":   {},
	"base":   {},
	"br":     {},
	"col":    {},
	"embed":  {},
	"hr":     {},
	"img":    {},
	"input":  {},
	"link":   {},
	"meta":   {},
	"source": {},
	"track":  {},
	"wbr":    {},
}

func tagMatchesName(rest, name string) bool {
	if len(rest) <= len(name) || !strings.EqualFold(rest[:len(name)], name) {
		return false
	}
	switch rest[len(name)] {
	case ' ', '\t', '\n', '\r', '>', '/':
		return true
	default:
		return false
	}
}

func isASCIIAlphaNumString(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') {
			return false
		}
	}
	return true
}

// ExtractElement extracts the element with `id="<id>"` from a hub-rendered HTML document,
// from its opening tag through its matching closing tag (handling nested same-named tags,
// HTML comments, and void elements). Mirrors crates/mixtape-web/src/fragments.rs::extract.
func ExtractElement(html, id string) (string, bool) {
	needle := ` id="` + id + `"`
	at := strings.Index(html, needle)
	if at < 0 {
		return "", false
	}
	start := strings.LastIndexByte(html[:at], '<')
	if start < 0 {
		return "", false
	}
	nameEndRel := strings.IndexAny(html[start+1:], " \t\n\r>/")
	if nameEndRel < 0 {
		return "", false
	}
	name := html[start+1 : start+1+nameEndRel]
	if !isASCIIAlphaNumString(name) {
		return "", false
	}
	openCloseRel := strings.IndexByte(html[start:], '>')
	if openCloseRel < 0 {
		return "", false
	}
	openEnd := start + openCloseRel + 1
	if _, isVoid := voidHTMLTags[strings.ToLower(name)]; isVoid {
		return html[start:openEnd], true
	}

	depth := 1
	pos := openEnd
	for pos < len(html) {
		off := strings.IndexByte(html[pos:], '<')
		if off < 0 {
			return "", false
		}
		tag := pos + off
		rest := html[tag+1:]
		if strings.HasPrefix(rest, "!--") {
			commentEnd := strings.Index(rest, "-->")
			if commentEnd < 0 {
				return "", false
			}
			pos = tag + 1 + commentEnd + 3
			continue
		}
		if closeRest, isClose := strings.CutPrefix(rest, "/"); isClose && tagMatchesName(closeRest, name) {
			gt := strings.IndexByte(html[tag:], '>')
			if gt < 0 {
				return "", false
			}
			end := tag + gt + 1
			depth--
			if depth == 0 {
				return html[start:end], true
			}
			pos = end
			continue
		}
		if tagMatchesName(rest, name) {
			gt := strings.IndexByte(html[tag:], '>')
			if gt < 0 {
				return "", false
			}
			end := tag + gt + 1
			if !strings.HasSuffix(html[:end], "/>") {
				depth++
			}
			pos = end
			continue
		}
		pos = tag + 1
	}
	return "", false
}

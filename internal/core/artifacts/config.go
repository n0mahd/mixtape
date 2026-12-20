package artifacts

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
)

// AllowedHeader is the closed set of response headers a published site may set.
type AllowedHeader string

const (
	// HeaderCacheControl is the Cache-Control header.
	HeaderCacheControl AllowedHeader = "cache-control"
	// HeaderContentLanguage is the Content-Language header.
	HeaderContentLanguage AllowedHeader = "content-language"
	// HeaderLink is the Link header.
	HeaderLink AllowedHeader = "link"
	// HeaderXRobotsTag is the X-Robots-Tag header.
	HeaderXRobotsTag AllowedHeader = "x-robots-tag"
	// HeaderAccessControlAllowOrigin is the Access-Control-Allow-Origin header.
	HeaderAccessControlAllowOrigin AllowedHeader = "access-control-allow-origin"
)

// ParseAllowedHeader parses a response header name case-insensitively.
func ParseAllowedHeader(name string) (AllowedHeader, bool) {
	switch strings.ToLower(name) {
	case "cache-control":
		return HeaderCacheControl, true
	case "content-language":
		return HeaderContentLanguage, true
	case "link":
		return HeaderLink, true
	case "x-robots-tag":
		return HeaderXRobotsTag, true
	case "access-control-allow-origin":
		return HeaderAccessControlAllowOrigin, true
	default:
		return "", false
	}
}

// Name returns the canonical lowercase header name.
func (h AllowedHeader) Name() string { return string(h) }

// Rank returns the declaration order matching Rust's derived Ord on AllowedHeader.
func (h AllowedHeader) Rank() int {
	switch h {
	case HeaderCacheControl:
		return 0
	case HeaderContentLanguage:
		return 1
	case HeaderLink:
		return 2
	case HeaderXRobotsTag:
		return 3
	case HeaderAccessControlAllowOrigin:
		return 4
	}
	return 100
}

// Pattern is a validated URL path pattern (exact "/about", named "/blog/:slug", or splat "/docs/*").
type Pattern string

// NewPattern validates a path pattern.
func NewPattern(s string) (Pattern, error) {
	if !strings.HasPrefix(s, "/") || len(s) > 512 {
		return "", fmt.Errorf("%s: a pattern is a path starting with /", s)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s: a pattern is a path starting with /", s)
		}
	}
	if idx := strings.IndexByte(s, '*'); idx >= 0 && idx != len(s)-1 {
		return "", fmt.Errorf("%s: * may only end a pattern", s)
	}
	return Pattern(s), nil
}

// String returns the pattern text.
func (p Pattern) String() string { return string(p) }

// Captures holds the named parameters and optional trailing splat captured by Pattern.Matches.
type Captures struct {
	Params map[string]string
	Splat  string
	HasSpl bool
}

// Apply substitutes :name and * / :splat placeholders into dest.
func (c Captures) Apply(dest string) string {
	segs := strings.Split(dest, "/")
	var out strings.Builder
	for i, seg := range segs {
		if i > 0 {
			out.WriteByte('/')
		}
		if seg == "*" || seg == ":splat" {
			if c.HasSpl {
				out.WriteString(c.Splat)
			}
		} else if name, ok := strings.CutPrefix(seg, ":"); ok {
			if v, exists := c.Params[name]; exists {
				out.WriteString(v)
			} else {
				out.WriteString(seg)
			}
		} else {
			out.WriteString(seg)
		}
	}
	return out.String()
}

// Matches tests whether path matches p and returns any captured parameters.
func (p Pattern) Matches(path string) (Captures, bool) {
	caps := Captures{Params: make(map[string]string)}
	pat := strings.Split(string(p), "/")
	got := strings.Split(path, "/")
	for i, seg := range pat {
		if seg == "*" && i == len(pat)-1 {
			if i <= len(got) {
				caps.Splat = strings.Join(got[i:], "/")
			}
			caps.HasSpl = true
			return caps, true
		}
		if i >= len(got) {
			return Captures{}, false
		}
		g := got[i]
		if name, ok := strings.CutPrefix(seg, ":"); ok {
			if g == "" {
				return Captures{}, false
			}
			caps.Params[name] = g
		} else if seg != g {
			return Captures{}, false
		}
	}
	if len(got) != len(pat) {
		return Captures{}, false
	}
	return caps, true
}

// Redirect defines one redirect rule in a site config.
type Redirect struct {
	From   Pattern `json:"from"`
	To     string  `json:"to"`
	Status uint16  `json:"status"`
}

// HeaderPair is one validated (AllowedHeader, value) pair.
type HeaderPair struct {
	Header AllowedHeader
	Value  string
}

// MarshalJSON encodes HeaderPair as a 2-element JSON array matching Rust's tuple.
func (h HeaderPair) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]string{h.Header.Name(), h.Value})
}

// UnmarshalJSON decodes a 2-element JSON tuple into HeaderPair.
func (h *HeaderPair) UnmarshalJSON(data []byte) error {
	var arr [2]string
	if err := json.Unmarshal(data, &arr); err != nil {
		return err
	}
	hdr, ok := ParseAllowedHeader(arr[0])
	if !ok {
		return fmt.Errorf("disallowed header %q", arr[0])
	}
	h.Header = hdr
	h.Value = arr[1]
	return nil
}

// HeaderRule attaches extra response headers to requests matching Source.
type HeaderRule struct {
	Source  Pattern      `json:"source"`
	Headers []HeaderPair `json:"headers"`
}

// Meta holds optional page metadata from the site config.
type Meta struct {
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Favicon     *FilePath `json:"favicon"`
}

// SiteConfig is the validated configuration for one artifact version.
type SiteConfig struct {
	CleanURLs bool         `json:"clean_urls"`
	Fallback  *FilePath    `json:"fallback"`
	Redirects []Redirect   `json:"redirects"`
	Headers   []HeaderRule `json:"headers"`
	Listing   bool         `json:"listing"`
	Meta      Meta         `json:"meta"`
}

// DefaultSiteConfig returns a SiteConfig with CleanURLs enabled and listing disabled.
func DefaultSiteConfig() SiteConfig {
	return SiteConfig{
		CleanURLs: true,
		Redirects: []Redirect{},
		Headers:   []HeaderRule{},
	}
}

// HeaderValueOK reports whether v is visible ASCII and spaces, 1..=1024 bytes.
func HeaderValueOK(v string) bool {
	if v == "" || len(v) > 1024 {
		return false
	}
	for i := range len(v) {
		b := v[i]
		if b != ' ' && (b < 0x21 || b > 0x7e) {
			return false
		}
	}
	return true
}

func clipRunes(s string, maxChars int) string {
	count := 0
	for i := range s {
		if count == maxChars {
			return s[:i]
		}
		count++
	}
	return s
}

func isASCIIGraphic(s string) bool {
	for i := range len(s) {
		b := s[i]
		if b < 0x21 || b > 0x7e {
			return false
		}
	}
	return true
}

// StripJSONC removes // and /* */ comments and trailing commas outside string literals.
func StripJSONC(text string) string {
	runes := []rune(text)
	var noComments []rune
	inStr := false
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if inStr {
			noComments = append(noComments, c)
			if c == '\\' && i+1 < len(runes) {
				i++
				noComments = append(noComments, runes[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			noComments = append(noComments, c)
		} else if c == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			i += 2
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			if i < len(runes) && runes[i] == '\n' {
				noComments = append(noComments, '\n')
			}
		} else if c == '/' && i+1 < len(runes) && runes[i+1] == '*' {
			i += 2
			for i+1 < len(runes) && (runes[i] != '*' || runes[i+1] != '/') {
				i++
			}
			if i+1 < len(runes) {
				i++ // skip '/'
			}
			noComments = append(noComments, ' ')
		} else {
			noComments = append(noComments, c)
		}
	}

	var cleaned strings.Builder
	cleaned.Grow(len(text))
	inStr = false
	for i := 0; i < len(noComments); i++ {
		c := noComments[i]
		if inStr {
			cleaned.WriteRune(c)
			if c == '\\' && i+1 < len(noComments) {
				i++
				cleaned.WriteRune(noComments[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
			cleaned.WriteRune(c)
		case ',':
			j := i + 1
			for j < len(noComments) && unicode.IsSpace(noComments[j]) {
				j++
			}
			if j >= len(noComments) || (noComments[j] != '}' && noComments[j] != ']') {
				cleaned.WriteRune(c)
			}
		default:
			cleaned.WriteRune(c)
		}
	}
	return cleaned.String()
}

type rawRedirect struct {
	From        string  `json:"from"`
	Source      string  `json:"source"`
	To          string  `json:"to"`
	Destination string  `json:"destination"`
	Status      *uint16 `json:"status"`
	StatusCode  *uint16 `json:"statusCode"`
	Type        *uint16 `json:"type"`
	Permanent   *bool   `json:"permanent"`
}

type rawHeaderItem struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type rawHeaderRule struct {
	Source  string          `json:"source"`
	Path    string          `json:"path"`
	Headers json.RawMessage `json:"headers"`
}

type rawMeta struct {
	Title       *string `json:"title"`
	Description *string `json:"description"`
	Favicon     *string `json:"favicon"`
}

const maxConfigJSONDepth = 128

func checkJSONObjectAndDepth(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	first, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := first.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("site config must be a JSON object")
	}
	depth := 1
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if depth == 0 {
			return errors.New("unexpected trailing JSON data in site config")
		}
		if d, isDelim := tok.(json.Delim); isDelim {
			switch d {
			case '{', '[':
				depth++
				if depth > maxConfigJSONDepth {
					return fmt.Errorf("site config exceeds maximum JSON nesting depth of %d", maxConfigJSONDepth)
				}
			case '}', ']':
				depth--
			}
		}
	}
}

// ParseSiteConfigJSONC parses a mixtape-artifact.json or sf.jsonc document (supporting
// both Mixtape and Spacefast key names) into a validated SiteConfig plus non-fatal warnings.
func ParseSiteConfigJSONC(text string) (SiteConfig, []string, error) {
	cleaned := StripJSONC(text)
	cleanedBytes := []byte(cleaned)
	if err := checkJSONObjectAndDepth(cleanedBytes); err != nil {
		return SiteConfig{}, nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(cleanedBytes, &top); err != nil {
		return SiteConfig{}, nil, err
	}
	if top == nil {
		return SiteConfig{}, nil, errors.New("site config must be a JSON object")
	}

	cfg := DefaultSiteConfig()
	var warnings []string

	knownKeys := map[string]struct{}{
		"clean_urls": {}, "cleanUrls": {}, "clean-urls": {},
		"fallback": {}, "spa": {}, "spaFallback": {}, "notFoundFallback": {},
		"redirects": {}, "headers": {},
		"listing": {}, "directoryListing": {}, "directory_listing": {},
		"meta": {}, "schema": {}, "$schema": {},
	}
	var unknown []string
	for k := range top {
		if _, ok := knownKeys[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	slices.Sort(unknown)
	for _, k := range unknown {
		warnings = append(warnings, fmt.Sprintf("Unknown config key %s was ignored.", k))
	}

	firstRaw := func(keys ...string) (json.RawMessage, bool) {
		for _, k := range keys {
			if raw, ok := top[k]; ok {
				return raw, true
			}
		}
		return nil, false
	}

	if raw, ok := firstRaw("clean_urls", "cleanUrls", "clean-urls"); ok {
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return SiteConfig{}, nil, err
		}
		cfg.CleanURLs = b
	}

	if raw, ok := firstRaw("fallback", "spa", "spaFallback", "notFoundFallback"); ok {
		var flag bool
		var pathStr string
		if err := json.Unmarshal(raw, &flag); err == nil {
			if flag {
				if fp, fpErr := NewFilePath("index.html"); fpErr == nil {
					cfg.Fallback = &fp
				}
			}
		} else if err = json.Unmarshal(raw, &pathStr); err == nil {
			fp, fpErr := NewFilePath(strings.TrimLeft(pathStr, "/"))
			if fpErr != nil {
				warnings = append(warnings, fmt.Sprintf("fallback ignored: %s", fpErr))
			} else {
				cfg.Fallback = &fp
			}
		} else if string(raw) != "null" {
			return SiteConfig{}, nil, err
		}
	}

	if raw, ok := top["redirects"]; ok && string(raw) != "null" {
		var rawList []rawRedirect
		if err := json.Unmarshal(raw, &rawList); err != nil {
			return SiteConfig{}, nil, err
		}
		limit := min(len(rawList), 200)
		for _, r := range rawList[:limit] {
			fromStr := r.From
			if fromStr == "" {
				fromStr = r.Source
			}
			toStr := r.To
			if toStr == "" {
				toStr = r.Destination
			}
			var status uint16
			switch {
			case r.Status != nil:
				status = *r.Status
			case r.StatusCode != nil:
				status = *r.StatusCode
			case r.Type != nil:
				status = *r.Type
			case r.Permanent != nil && *r.Permanent:
				status = 308
			default:
				status = 307
			}
			if !slices.Contains([]uint16{301, 302, 303, 307, 308}, status) {
				warnings = append(warnings, fmt.Sprintf("Redirect from %s ignored: status %d.", fromStr, status))
				continue
			}
			toOK := (strings.HasPrefix(toStr, "/") && !strings.HasPrefix(toStr, "//")) ||
				strings.HasPrefix(toStr, "https://") ||
				strings.HasPrefix(toStr, "http://")
			if !toOK || len(toStr) > 1024 || !isASCIIGraphic(toStr) {
				warnings = append(warnings, fmt.Sprintf("Redirect from %s ignored: bad destination.", fromStr))
				continue
			}
			pat, patErr := NewPattern(fromStr)
			if patErr != nil {
				warnings = append(warnings, fmt.Sprintf("Redirect ignored: %s.", patErr))
				continue
			}
			cfg.Redirects = append(cfg.Redirects, Redirect{From: pat, To: toStr, Status: status})
		}
	}

	if raw, ok := top["headers"]; ok && string(raw) != "null" {
		var rawRules []rawHeaderRule
		if err := json.Unmarshal(raw, &rawRules); err != nil {
			return SiteConfig{}, nil, err
		}
		limit := min(len(rawRules), 100)
		for _, h := range rawRules[:limit] {
			srcStr := h.Source
			if srcStr == "" {
				srcStr = h.Path
			}
			src, patErr := NewPattern(srcStr)
			if patErr != nil {
				warnings = append(warnings, fmt.Sprintf("Headers ignored: %s.", patErr))
				continue
			}
			var pairs [][2]string
			var list []rawHeaderItem
			var hmap map[string]string
			if len(h.Headers) > 0 && string(h.Headers) != "null" {
				if err := json.Unmarshal(h.Headers, &list); err == nil {
					for _, item := range list {
						k := item.Key
						if k == "" {
							k = item.Name
						}
						pairs = append(pairs, [2]string{k, item.Value})
					}
				} else if err = json.Unmarshal(h.Headers, &hmap); err == nil {
					keys := make([]string, 0, len(hmap))
					for k := range hmap {
						keys = append(keys, k)
					}
					slices.Sort(keys)
					for _, k := range keys {
						pairs = append(pairs, [2]string{k, hmap[k]})
					}
				} else {
					return SiteConfig{}, nil, err
				}
			}
			var headers []HeaderPair
			for _, kv := range pairs {
				allowed, okAllowed := ParseAllowedHeader(kv[0])
				if !okAllowed {
					warnings = append(warnings, fmt.Sprintf("Header %s isn't one a site may set.", kv[0]))
					continue
				}
				if !HeaderValueOK(kv[1]) {
					warnings = append(warnings, fmt.Sprintf("Header %s ignored: its value isn't plain text.", kv[0]))
					continue
				}
				headers = append(headers, HeaderPair{Header: allowed, Value: kv[1]})
			}
			if len(headers) > 0 {
				cfg.Headers = append(cfg.Headers, HeaderRule{Source: src, Headers: headers})
			}
		}
	}

	if raw, ok := firstRaw("listing", "directoryListing", "directory_listing"); ok {
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return SiteConfig{}, nil, err
		}
		cfg.Listing = b
	}

	if raw, ok := top["meta"]; ok && string(raw) != "null" {
		var m rawMeta
		if err := json.Unmarshal(raw, &m); err != nil {
			return SiteConfig{}, nil, err
		}
		if m.Title != nil {
			cfg.Meta.Title = clipRunes(*m.Title, MaxTitleChars)
		}
		if m.Description != nil {
			cfg.Meta.Description = clipRunes(*m.Description, MaxDescriptionChars)
		}
		if m.Favicon != nil {
			fp, fpErr := NewFilePath(strings.TrimLeft(*m.Favicon, "/"))
			if fpErr != nil {
				warnings = append(warnings, fmt.Sprintf("favicon ignored: %s", fpErr))
			} else {
				cfg.Meta.Favicon = &fp
			}
		}
	}

	return cfg, warnings, nil
}

// HeadersFor returns the effective extra response headers for path (last rule winning per header).
func (c SiteConfig) HeadersFor(path string) []HeaderPair {
	byHeader := make(map[AllowedHeader]string)
	for _, rule := range c.Headers {
		if _, ok := rule.Source.Matches(path); ok {
			for _, hp := range rule.Headers {
				byHeader[hp.Header] = hp.Value
			}
		}
	}
	out := make([]HeaderPair, 0, len(byHeader))
	for h, v := range byHeader {
		out = append(out, HeaderPair{Header: h, Value: v})
	}
	slices.SortFunc(out, func(a, b HeaderPair) int {
		return cmp.Compare(a.Header.Rank(), b.Header.Rank())
	})
	return out
}

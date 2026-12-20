package cookies

import (
	"encoding/json"
	"slices"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// WireCookie carries one cookie on the wire (/api/cookies/sync) with its value
// quarantined inside kernel.SecretString so it cannot be logged accidentally.
type WireCookie struct {
	Meta  CookieMeta
	Value *kernel.SecretString
}

// String redacts the cookie value in fmt output.
func (c WireCookie) String() string {
	return "WireCookie(" + c.Meta.Domain + "/" + c.Meta.Name + "=[REDACTED])"
}

// GoString redacts the cookie value in %#v formatting.
func (c WireCookie) GoString() string {
	return c.String()
}

type wireCookieJSON struct {
	Domain       string       `json:"domain"`
	Name         string       `json:"name"`
	Path         string       `json:"path"`
	HostOnly     bool         `json:"host_only"`
	Secure       bool         `json:"secure"`
	HTTPOnly     bool         `json:"http_only"`
	SameSite     SameSite     `json:"same_site"`
	Expires      *int64       `json:"expires"`
	BoundHint    bool         `json:"bound_hint"`
	SourceScheme SourceScheme `json:"source_scheme"`
	Value        string       `json:"value"`
}

// MarshalJSON encodes WireCookie in the flat wire format spoken by /api/cookies/sync.
func (c WireCookie) MarshalJSON() ([]byte, error) {
	ss := c.Meta.SameSite
	if ss == "" {
		ss = SameSiteUnspecified
	}
	scheme := c.Meta.SourceScheme
	if scheme == "" {
		scheme = SourceSchemeUnspecified
	}
	val := ""
	if c.Value != nil {
		val = c.Value.Expose()
	}
	return json.Marshal(wireCookieJSON{
		Domain:       c.Meta.Domain,
		Name:         c.Meta.Name,
		Path:         c.Meta.Path,
		HostOnly:     c.Meta.HostOnly,
		Secure:       c.Meta.Secure,
		HTTPOnly:     c.Meta.HTTPOnly,
		SameSite:     ss,
		Expires:      c.Meta.Expires,
		BoundHint:    c.Meta.BoundHint,
		SourceScheme: scheme,
		Value:        val,
	})
}

// UnmarshalJSON decodes a flat wire cookie straight into a SecretString.
func (c *WireCookie) UnmarshalJSON(data []byte) error {
	aux := wireCookieJSON{
		SameSite:     SameSiteUnspecified,
		SourceScheme: SourceSchemeUnspecified,
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.SameSite == "" {
		aux.SameSite = SameSiteUnspecified
	}
	if aux.SourceScheme == "" {
		aux.SourceScheme = SourceSchemeUnspecified
	}
	c.Meta = CookieMeta{
		CookieKey: CookieKey{
			Domain: aux.Domain,
			Name:   aux.Name,
			Path:   aux.Path,
		},
		HostOnly:     aux.HostOnly,
		Secure:       aux.Secure,
		HTTPOnly:     aux.HTTPOnly,
		SameSite:     aux.SameSite,
		Expires:      aux.Expires,
		BoundHint:    aux.BoundHint,
		SourceScheme: aux.SourceScheme,
	}
	c.Value = kernel.NewSecretString(aux.Value)
	return nil
}

// SyncRequest is the JSON payload sent by a paired machine to POST /api/cookies/sync.
type SyncRequest struct {
	Protocol uint32        `json:"protocol"`
	Consent  Consent       `json:"consent"`
	Browsers []string      `json:"browsers"`
	Since    uint64        `json:"since"`
	Seen     []SeenDomain  `json:"seen"`
	Cookies  *[]WireCookie `json:"cookies,omitempty"`
	Partial  bool          `json:"partial,omitempty"`
	Sink     *SinkStatus   `json:"sink,omitempty"`
	Source   *SourceStatus `json:"source,omitempty"`
}

// ParsedBrowsers returns the known Browsers from req.Browsers, sorted and deduplicated.
func (r SyncRequest) ParsedBrowsers() []Browser {
	seen := make(map[Browser]struct{}, len(r.Browsers))
	out := make([]Browser, 0, len(r.Browsers))
	for _, raw := range r.Browsers {
		b, ok := BrowserFromSlug(raw)
		if !ok {
			continue
		}
		if _, dup := seen[b]; dup {
			continue
		}
		seen[b] = struct{}{}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b Browser) int {
		return a.Rank() - b.Rank()
	})
	return out
}

// SyncAnswer is the hub's JSON response to POST /api/cookies/sync.
type SyncAnswer struct {
	Protocol   uint32       `json:"protocol"`
	Enabled    bool         `json:"enabled"`
	Role       Role         `json:"role"`
	Browser    *Browser     `json:"browser"`
	Policy     PolicyAnswer `json:"policy"`
	Accepted   int          `json:"accepted"`
	Dropped    int          `json:"dropped"`
	Generation uint64       `json:"generation"`
	Full       bool         `json:"full"`
	Domains    []string     `json:"domains"`
	Cookies    []WireCookie `json:"cookies"`
	Delete     []Tombstone  `json:"delete"`
}

// MarshalJSON ensures nil slices serialize as [] rather than null.
func (a SyncAnswer) MarshalJSON() ([]byte, error) {
	type alias SyncAnswer
	cp := alias(a)
	if cp.Domains == nil {
		cp.Domains = []string{}
	}
	if cp.Cookies == nil {
		cp.Cookies = []WireCookie{}
	}
	if cp.Delete == nil {
		cp.Delete = []Tombstone{}
	}
	return json.Marshal(cp)
}

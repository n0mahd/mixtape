//go:build unix

package cookies

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/n0mahd/mixtape/internal/crypto"
)

// SyncRequest is a machine's POST /api/cookies/sync payload.
type SyncRequest struct {
	Protocol uint32        `json:"protocol"`
	Consent  Consent       `json:"consent"`
	Browsers []string      `json:"browsers"`
	Since    uint64        `json:"since"`
	Seen     []SeenDomain  `json:"seen"`
	Cookies  []*Cookie     `json:"-"`
	HasPush  bool          `json:"-"`
	Sink     *SinkStatus   `json:"sink,omitempty"`
	Source   *SourceStatus `json:"source,omitempty"`
}

// String redacts SyncRequest so cookie values can never be logged.
func (r SyncRequest) String() string {
	return fmt.Sprintf("SyncRequest{protocol=%d since=%d seen=%d cookies=%d}", r.Protocol, r.Since, len(r.Seen), len(r.Cookies))
}

// GoString redacts SyncRequest in %#v formatting.
func (r SyncRequest) GoString() string {
	return r.String()
}

type outCookieWire struct {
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

// ToJSON encodes SyncRequest into a *crypto.SecretBytes buffer so the caller
// can zero the serialized payload immediately after transmitting it.
func (r *SyncRequest) ToJSON() (*crypto.SecretBytes, error) {
	if r == nil {
		return nil, errors.New("nil sync request")
	}
	browsers := r.Browsers
	if browsers == nil {
		browsers = []string{}
	}
	seen := r.Seen
	if seen == nil {
		seen = []SeenDomain{}
	}

	type wireReq struct {
		Protocol uint32          `json:"protocol"`
		Consent  Consent         `json:"consent"`
		Browsers []string        `json:"browsers"`
		Since    uint64          `json:"since"`
		Seen     []SeenDomain    `json:"seen"`
		Cookies  []outCookieWire `json:"cookies,omitempty"`
		Sink     *SinkStatus     `json:"sink,omitempty"`
		Source   *SourceStatus   `json:"source,omitempty"`
	}

	wr := wireReq{
		Protocol: r.Protocol,
		Consent:  r.Consent,
		Browsers: browsers,
		Since:    r.Since,
		Seen:     seen,
		Sink:     r.Sink,
		Source:   r.Source,
	}

	// Note: when HasPush is true and Cookies is empty, we must emit "cookies":[]
	// (matching Rust's Option<&[Cookie]> = Some(&[])), whereas HasPush == false omits "cookies".
	if r.HasPush {
		outCookies := make([]outCookieWire, 0, len(r.Cookies))
		for _, c := range r.Cookies {
			if c == nil {
				continue
			}
			var val string
			if c.Value != nil {
				// One of the three sanctioned exposure sites: pushing kept cookies to the hub.
				val = string(c.Value.Bytes())
			}
			outCookies = append(outCookies, outCookieWire{
				Domain:       c.Meta.Key.Domain,
				Name:         c.Meta.Key.Name,
				Path:         c.Meta.Key.Path,
				HostOnly:     c.Meta.HostOnly,
				Secure:       c.Meta.Secure,
				HTTPOnly:     c.Meta.HTTPOnly,
				SameSite:     c.Meta.SameSite.Normalized(),
				Expires:      c.Meta.Expires,
				BoundHint:    c.Meta.BoundHint,
				SourceScheme: c.Meta.SourceScheme.Normalized(),
				Value:        val,
			})
		}
		if len(outCookies) == 0 {
			// Encode with an explicit empty cookies array (encoding/json omitempty would omit empty slice).
			return encodeSyncRequestWithEmptyCookies(r.Protocol, r.Consent, browsers, r.Since, seen, r.Sink, r.Source)
		}
		wr.Cookies = outCookies
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wr); err != nil {
		clear(buf.Bytes())
		return nil, err
	}
	raw := buf.Bytes()
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		raw = raw[:len(raw)-1]
	}
	out := crypto.NewSecretBytes(raw)
	clear(buf.Bytes())
	return out, nil
}

func encodeSyncRequestWithEmptyCookies(
	protocol uint32,
	consent Consent,
	browsers []string,
	since uint64,
	seen []SeenDomain,
	sink *SinkStatus,
	source *SourceStatus,
) (*crypto.SecretBytes, error) {
	type wireEmpty struct {
		Protocol uint32          `json:"protocol"`
		Consent  Consent         `json:"consent"`
		Browsers []string        `json:"browsers"`
		Since    uint64          `json:"since"`
		Seen     []SeenDomain    `json:"seen"`
		Cookies  []outCookieWire `json:"cookies"`
		Sink     *SinkStatus     `json:"sink,omitempty"`
		Source   *SourceStatus   `json:"source,omitempty"`
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wireEmpty{
		Protocol: protocol,
		Consent:  consent,
		Browsers: browsers,
		Since:    since,
		Seen:     seen,
		Cookies:  []outCookieWire{},
		Sink:     sink,
		Source:   source,
	}); err != nil {
		clear(buf.Bytes())
		return nil, err
	}
	raw := buf.Bytes()
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		raw = raw[:len(raw)-1]
	}
	out := crypto.NewSecretBytes(raw)
	clear(buf.Bytes())
	return out, nil
}

// InCookie is one cookie received from the hub for injection into this sink.
type InCookie struct {
	Meta  CookieMeta
	Value *crypto.SecretBytes
	Len   int
}

// NewInCookie builds an InCookie holding a copy of value in SecretBytes.
func NewInCookie(meta CookieMeta, value []byte) *InCookie {
	return &InCookie{
		Meta:  meta,
		Value: crypto.NewSecretBytes(value),
		Len:   len(value),
	}
}

// Zero wipes the incoming cookie's secret value from memory.
func (c *InCookie) Zero() {
	if c == nil {
		return
	}
	c.Value.Zero()
	c.Value = nil
}

// String redacts InCookie so its value can never be logged.
func (c InCookie) String() string {
	return fmt.Sprintf("InCookie{%s/%s len=%d}", c.Meta.Key.Domain, c.Meta.Key.Name, c.Len)
}

// GoString redacts InCookie in %#v formatting.
func (c InCookie) GoString() string {
	return c.String()
}

// UnmarshalJSON parses a flat hub cookie object into InCookie, storing the value
// in *crypto.SecretBytes and recording its byte length.
func (c *InCookie) UnmarshalJSON(data []byte) error {
	var w struct {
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
		Value        *string      `json:"value"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.Value == nil {
		return errors.New("missing cookie value field")
	}
	c.Meta = CookieMeta{
		Key: CookieKey{
			Domain: w.Domain,
			Name:   w.Name,
			Path:   w.Path,
		},
		HostOnly:     w.HostOnly,
		Secure:       w.Secure,
		HTTPOnly:     w.HTTPOnly,
		SameSite:     w.SameSite.Normalized(),
		Expires:      w.Expires,
		BoundHint:    w.BoundHint,
		SourceScheme: w.SourceScheme.Normalized(),
	}
	c.Len = len(*w.Value)
	c.Value = crypto.NewSecretBytes([]byte(*w.Value))
	return nil
}

// SyncAnswer is the hub's response to POST /api/cookies/sync.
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
	Cookies    []*InCookie  `json:"cookies"`
	Delete     []Tombstone  `json:"delete"`
}

// Zero wipes every incoming cookie value held by SyncAnswer.
func (a *SyncAnswer) Zero() {
	if a == nil {
		return
	}
	for _, c := range a.Cookies {
		c.Zero()
	}
	a.Cookies = nil
}

// String redacts SyncAnswer so cookie values can never appear in logs.
func (a SyncAnswer) String() string {
	return fmt.Sprintf("SyncAnswer{protocol=%d enabled=%v role=%s gen=%d full=%v domains=%d cookies=%d delete=%d}",
		a.Protocol, a.Enabled, a.Role, a.Generation, a.Full, len(a.Domains), len(a.Cookies), len(a.Delete))
}

// GoString redacts SyncAnswer in %#v formatting.
func (a SyncAnswer) GoString() string {
	return a.String()
}

// ParseSyncAnswer decodes a hub sync response JSON without ever echoing raw JSON
// or cookie values in error messages.
func ParseSyncAnswer(body []byte) (*SyncAnswer, error) {
	var ans SyncAnswer
	if err := json.Unmarshal(body, &ans); err != nil {
		var synErr *json.SyntaxError
		if errors.As(err, &synErr) {
			return nil, fmt.Errorf("the hub's cookie answer isn't valid (offset %d)", synErr.Offset)
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, fmt.Errorf("the hub's cookie answer isn't valid (offset %d)", typeErr.Offset)
		}
		return nil, errors.New("the hub's cookie answer isn't valid")
	}
	return &ans, nil
}

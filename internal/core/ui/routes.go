package ui

import (
	"path"
	"strings"
)

// RouteMeta describes one of the canonical top-level Mixtape UI surfaces.
type RouteMeta struct {
	Path   string   `json:"path"`
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Stripe string   `json:"stripe,omitempty"`
	Icon   string   `json:"icon,omitempty"`
	Group  NavGroup `json:"group"`
	OptIn  bool     `json:"opt_in,omitempty"`
}

// CanonicalRoutes lists the canonical top-level Mixtape surfaces in navigation order.
// Standalone /routines remains directly routable (with BackRoute: "/settings")
// rather than appearing in the sidebar nav rail.
var CanonicalRoutes = []RouteMeta{
	{Path: "/", ID: "home", Title: "Home", Icon: "home", Group: NavGroupPrimary},
	{Path: "/board", ID: "board", Title: "Board", Stripe: "board", Icon: "board", Group: NavGroupPrimary},
	{Path: "/skills", ID: "skills", Title: "Skills", Stripe: "skills", Icon: "skills", Group: NavGroupPrimary},
	{Path: "/instructions", ID: "instructions", Title: "Instructions", Stripe: "instructions", Icon: "instructions", Group: NavGroupPrimary},
	{Path: "/memory", ID: "memory", Title: "Memory", Stripe: "memory", Icon: "memory", Group: NavGroupPrimary},
	{Path: "/hooks", ID: "hooks", Title: "Hooks", Stripe: "hooks", Icon: "hooks", Group: NavGroupPrimary},
	{Path: "/mcp", ID: "mcp", Title: "MCP", Stripe: "mcp", Icon: "mcp", Group: NavGroupPrimary},
	{Path: "/cookies", ID: "cookies", Title: "Cookies", Stripe: "cookies", Icon: "cookies", Group: NavGroupPrimary, OptIn: true},
	{Path: "/machines", ID: "machines", Title: "Machines", Icon: "machines", Group: NavGroupSecondary},
	{Path: "/agents", ID: "agents", Title: "Agents", Icon: "agents", Group: NavGroupSecondary},
	{Path: "/artifacts", ID: "artifacts", Title: "Artifacts", Icon: "artifacts", Group: NavGroupSecondary, OptIn: true},
	{Path: "/settings", ID: "settings", Title: "Settings", Icon: "settings", Group: NavGroupFooter},
	{Path: "/_desktop/this-machine", ID: "this-machine", Title: "This machine", Icon: "this-machine", Group: NavGroupFooter},
}

// RouteByPath returns the RouteMeta for the top-level surface owning rawPath,
// if it matches one of the canonical Mixtape surfaces.
func RouteByPath(rawPath string) (RouteMeta, bool) {
	norm, ok := NormalizeRoute(rawPath)
	if !ok {
		return RouteMeta{}, false
	}
	cleanPath := stripQueryAndFragment(norm)
	for _, r := range CanonicalRoutes {
		if cleanPath == r.Path {
			return r, true
		}
		if r.Path != "/" && strings.HasPrefix(cleanPath, r.Path+"/") {
			return r, true
		}
	}
	return RouteMeta{}, false
}

// IsSafeRoute reports whether raw is a safe internal application route.
// It rejects empty strings, non-leading-slash paths, protocol-relative paths ("//"),
// backslashes, ASCII control characters, multi-pass encoded traversal or scheme
// smuggling, and unsafe schemes such as "javascript:".
func IsSafeRoute(raw string) bool {
	_, ok := NormalizeRoute(raw)
	return ok
}

// NormalizeRoute validates and normalizes an internal application route.
// It preserves query strings and fragments while cleaning the path component.
func NormalizeRoute(raw string) (string, bool) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", false
	}
	if !hasOnlySafeRouteBytes(raw) {
		return "", false
	}
	if strings.Contains(raw, "\\") {
		return "", false
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "", false
	}
	if hasUnsafeScheme(raw) {
		return "", false
	}

	// Check multi-pass percent-decoded path for traversal, backslashes, control chars, or "//".
	pathPart, suffix := splitPathSuffix(raw)
	if !isSafeDecodedPath(pathPart) {
		return "", false
	}

	cleaned := path.Clean(pathPart)
	if !strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "//") {
		return "", false
	}
	if strings.Contains(cleaned, "..") {
		return "", false
	}
	return cleaned + suffix, true
}

func hasOnlySafeRouteBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b == 0x7f {
			return false
		}
	}
	return true
}

func hasUnsafeScheme(s string) bool {
	lower := strings.ToLower(s)
	for _, bad := range []string{"javascript:", "data:", "vbscript:", "file:"} {
		if strings.Contains(lower, bad) {
			return true
		}
	}
	return false
}

func splitPathSuffix(raw string) (string, string) {
	idx := strings.IndexAny(raw, "?#")
	if idx < 0 {
		return raw, ""
	}
	return raw[:idx], raw[idx:]
}

func stripQueryAndFragment(raw string) string {
	p, _ := splitPathSuffix(raw)
	return p
}

func isSafePathSnapshot(s string) bool {
	if !hasOnlySafeRouteBytes(s) || strings.Contains(s, "\\") || strings.HasPrefix(s, "//") || strings.Contains(s, "//") {
		return false
	}
	if hasUnsafeScheme(s) {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func isSafeDecodedPath(p string) bool {
	cur := p
	for pass := 0; pass < 3; pass++ {
		if !isSafePathSnapshot(cur) {
			return false
		}
		dec, ok := percentUnescape(cur)
		if !ok {
			return false
		}
		if dec == cur {
			return true
		}
		cur = dec
	}
	if !isSafePathSnapshot(cur) {
		return false
	}
	dec, ok := percentUnescape(cur)
	return ok && dec == cur
}

func percentUnescape(s string) (string, bool) {
	if !strings.Contains(s, "%") {
		return s, true
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' {
			if i+2 >= len(s) {
				return "", false
			}
			v, err := parseHexByte(s[i+1], s[i+2])
			if err != nil {
				return "", false
			}
			b.WriteByte(v)
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String(), true
}

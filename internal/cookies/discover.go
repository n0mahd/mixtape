//go:build unix

package cookies

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	maxProfilesINIBytes       int64 = 1 << 20
	maxLocalStateBytes        int64 = 4 << 20
	maxBinaryCookiesBytes     int64 = 32 << 20
	maxBinaryCookiesPages           = 4096
	maxBinaryCookiesPerPage         = 8192
	maxBinaryCookiesTotalRecs       = 32_768
)

var safariBinaryCookiesPaths = [...]string{
	"Library/Cookies/Cookies.binarycookies",
	"Library/Containers/com.apple.Safari/Data/Library/Cookies/Cookies.binarycookies",
}

// BrowserRoots returns the home-relative directories where browser profiles live on osKind.
func BrowserRoots(browser Browser, osKind OS) []string {
	switch osKind {
	case OSLinux:
		switch browser {
		case BrowserFirefox:
			return []string{
				".mozilla/firefox",
				".config/mozilla/firefox",
				"snap/firefox/common/.mozilla/firefox",
				".var/app/org.mozilla.firefox/.mozilla/firefox",
			}
		case BrowserZen:
			return []string{".zen", ".config/zen"}
		case BrowserLibreWolf:
			return []string{".librewolf"}
		case BrowserFloorp:
			return []string{".floorp"}
		case BrowserChrome:
			return []string{".config/google-chrome"}
		case BrowserChromium:
			return []string{".config/chromium"}
		case BrowserBrave:
			return []string{".config/BraveSoftware/Brave-Browser"}
		case BrowserEdge:
			return []string{".config/microsoft-edge"}
		case BrowserArdia:
			return []string{".local/share/ardia-gpui/Chromium", ".config/Ardia"}
		case BrowserArc, BrowserDia, BrowserSafari:
			return nil
		default:
			return nil
		}
	case OSMacOS:
		switch browser {
		case BrowserFirefox:
			return []string{"Library/Application Support/Firefox"}
		case BrowserZen:
			return []string{"Library/Application Support/zen"}
		case BrowserLibreWolf:
			return []string{"Library/Application Support/librewolf"}
		case BrowserFloorp:
			return []string{"Library/Application Support/Floorp"}
		case BrowserChrome:
			return []string{"Library/Application Support/Google/Chrome"}
		case BrowserChromium:
			return []string{"Library/Application Support/Chromium"}
		case BrowserBrave:
			return []string{"Library/Application Support/BraveSoftware/Brave-Browser"}
		case BrowserEdge:
			return []string{"Library/Application Support/Microsoft Edge"}
		case BrowserArc:
			return []string{"Library/Application Support/Arc/User Data"}
		case BrowserDia:
			return []string{"Library/Application Support/Dia/User Data"}
		case BrowserArdia:
			return []string{"Library/Application Support/Ardia"}
		case BrowserSafari:
			return nil
		default:
			return nil
		}
	default:
		return nil
	}
}

// BrowserKeyring returns the OS keyring descriptor for Chromium-family browsers, or (zero, false) for others.
func BrowserKeyring(browser Browser) (Keyring, bool) {
	switch browser {
	case BrowserChrome:
		return Keyring{
			MacOS:     [][2]string{{"Chrome Safe Storage", "Chrome"}},
			LinuxApps: []string{"chrome"},
			KWallet:   [][2]string{{"Chrome Keys", "Chrome Safe Storage"}},
		}, true
	case BrowserChromium:
		return Keyring{
			MacOS:     [][2]string{{"Chromium Safe Storage", "Chromium"}},
			LinuxApps: []string{"chromium"},
			KWallet:   [][2]string{{"Chromium Keys", "Chromium Safe Storage"}},
		}, true
	case BrowserBrave:
		return Keyring{
			MacOS:     [][2]string{{"Brave Safe Storage", "Brave"}},
			LinuxApps: []string{"brave"},
			KWallet:   [][2]string{{"Brave Keys", "Brave Safe Storage"}},
		}, true
	case BrowserEdge:
		return Keyring{
			MacOS:     [][2]string{{"Microsoft Edge Safe Storage", "Microsoft Edge"}},
			LinuxApps: []string{"edge"},
			KWallet:   [][2]string{{"Microsoft Edge Keys", "Microsoft Edge Safe Storage"}},
		}, true
	case BrowserArc:
		return Keyring{
			MacOS: [][2]string{{"Arc Safe Storage", "Arc"}},
		}, true
	case BrowserDia:
		return Keyring{
			MacOS: [][2]string{{"Dia Safe Storage", "Dia"}},
		}, true
	case BrowserArdia:
		return Keyring{
			MacOS: [][2]string{
				{"Ardia Safe Storage", "Ardia"},
				{"Chromium Safe Storage", "Chromium"},
			},
			LinuxApps: []string{"ardia", "chromium"},
			KWallet: [][2]string{
				{"Ardia Keys", "Ardia Safe Storage"},
				{"Chromium Keys", "Chromium Safe Storage"},
			},
		}, true
	case BrowserFirefox, BrowserZen, BrowserLibreWolf, BrowserFloorp, BrowserSafari:
		return Keyring{}, false
	default:
		return Keyring{}, false
	}
}

// Profile describes one local browser profile with a cookie database.
type Profile struct {
	Browser Browser
	Name    string
	Dir     string
	DB      string
	Default bool
}

// Spec returns "browser:profile" matching [cookies] browsers config format.
func (p Profile) Spec() string {
	return fmt.Sprintf("%s:%s", p.Browser.Slug(), p.Name)
}

// Modified returns the most recent modification time of the profile's DB or WAL.
func (p Profile) Modified() (time.Time, bool) {
	var best time.Time
	found := false
	for _, path := range [2]string{p.DB, WALPath(p.DB)} {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		mt := info.ModTime()
		if !found || mt.After(best) {
			best = mt
			found = true
		}
	}
	return best, found
}

type firefoxProfileEntry struct {
	name    string
	dir     string
	isDeflt bool
}

func firefoxProfiles(root string) []firefoxProfileEntry {
	iniPath := filepath.Join(root, "profiles.ini")
	raw, err := safefs.ReadBoundedRegular(iniPath, maxProfilesINIBytes)
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	text := string(raw)

	var out []firefoxProfileEntry
	installDefault := ""
	hasInstallDefault := false
	section := ""
	var (
		name      string
		hasName   bool
		pathVal   string
		hasPath   bool
		relative  = true
		isDefault = false
	)
	flush := func() {
		if strings.HasPrefix(section, "Profile") && hasPath {
			dir := pathVal
			if relative {
				dir = filepath.Join(root, pathVal)
			}
			n := name
			if !hasName {
				n = filepath.Base(dir)
			}
			out = append(out, firefoxProfileEntry{name: n, dir: dir, isDeflt: isDefault})
		}
		name = ""
		hasName = false
		pathVal = ""
		hasPath = false
		relative = true
		isDefault = false
	}

	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			section = line[1 : len(line)-1]
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "Name":
			name = v
			hasName = true
		case "Default":
			if strings.HasPrefix(section, "Install") {
				installDefault = v
				hasInstallDefault = true
			} else {
				isDefault = v == "1"
			}
		case "Path":
			pathVal = v
			hasPath = true
		case "IsRelative":
			relative = v != "0"
		}
	}
	flush()

	if hasInstallDefault {
		targetDir := filepath.Join(root, installDefault)
		matchedAny := false
		for _, entry := range out {
			if entry.dir == targetDir || pathEndsWith(entry.dir, installDefault) {
				matchedAny = true
				break
			}
		}
		if matchedAny {
			for i := range out {
				out[i].isDeflt = out[i].dir == targetDir || pathEndsWith(out[i].dir, installDefault)
			}
		}
	}
	return out
}

func pathEndsWith(fullPath, suffix string) bool {
	cleanFull := filepath.Clean(fullPath)
	cleanSuffix := filepath.Clean(suffix)
	if cleanFull == cleanSuffix {
		return true
	}
	return strings.HasSuffix(cleanFull, string(filepath.Separator)+cleanSuffix)
}

func chromiumProfiles(root string) []string {
	raw, err := safefs.ReadBoundedRegular(filepath.Join(root, "Local State"), maxLocalStateBytes)
	if err == nil {
		var parsed struct {
			Profile struct {
				InfoCache map[string]json.RawMessage `json:"info_cache"`
			} `json:"profile"`
		}
		if jsonErr := json.Unmarshal(raw, &parsed); jsonErr == nil && len(parsed.Profile.InfoCache) > 0 {
			names := make([]string, 0, len(parsed.Profile.InfoCache))
			for k := range parsed.Profile.InfoCache {
				names = append(names, k)
			}
			slices.Sort(names)
			return names
		}
	}
	return []string{"Default"}
}

func isRegularOrFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info != nil && !info.IsDir()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info != nil && info.IsDir()
}

func chromiumDB(dir string) (string, bool) {
	candidates := [2]string{
		filepath.Join(dir, "Network", "Cookies"),
		filepath.Join(dir, "Cookies"),
	}
	for _, c := range candidates {
		if isRegularOrFile(c) {
			return c, true
		}
	}
	return "", false
}

func hasProfileDB(profiles []Profile, dbPath string) bool {
	for _, p := range profiles {
		if p.DB == dbPath {
			return true
		}
	}
	return false
}

// ProfilesOf finds every profile of browser with a cookie store under home on osKind.
func ProfilesOf(home string, browser Browser, osKind OS) []Profile {
	var out []Profile
	for _, rel := range BrowserRoots(browser, osKind) {
		root := filepath.Join(home, rel)
		if !isDir(root) {
			continue
		}
		switch browser.Family() {
		case BrowserFamilyFirefox:
			for _, entry := range firefoxProfiles(root) {
				dbPath := filepath.Join(entry.dir, "cookies.sqlite")
				if isRegularOrFile(dbPath) && !hasProfileDB(out, dbPath) {
					out = append(out, Profile{
						Browser: browser,
						Name:    entry.name,
						Dir:     entry.dir,
						DB:      dbPath,
						Default: entry.isDeflt,
					})
				}
			}
		case BrowserFamilyChromium:
			for _, name := range chromiumProfiles(root) {
				if strings.ContainsRune(name, '/') || strings.Contains(name, "..") {
					continue
				}
				dir := filepath.Join(root, name)
				if dbPath, ok := chromiumDB(dir); ok && !hasProfileDB(out, dbPath) {
					out = append(out, Profile{
						Browser: browser,
						Name:    name,
						Dir:     dir,
						DB:      dbPath,
						Default: name == "Default",
					})
				}
			}
		case BrowserFamilySafari:
			// Safari profiles are not SQLite-based; discovery reads .binarycookies separately.
		}
	}
	return out
}

// AllProfiles lists every supported browser profile with a cookie store under home.
func AllProfiles(home string, osKind OS) []Profile {
	var out []Profile
	for _, b := range AllBrowsers {
		out = append(out, ProfilesOf(home, b, osKind)...)
	}
	return out
}

func defaultProfileOf(profiles []Profile) (Profile, bool) {
	for _, p := range profiles {
		if p.Default {
			return p, true
		}
	}
	if len(profiles) == 0 {
		return Profile{}, false
	}
	best := profiles[0]
	bestTime, bestHas := best.Modified()
	for _, p := range profiles[1:] {
		t, has := p.Modified()
		if has && (!bestHas || t.After(bestTime)) {
			best = p
			bestTime = t
			bestHas = true
		}
	}
	return best, true
}

// SelectProfiles resolves the profiles a source reads from configured specs, hubPick, or newest browser.
func SelectProfiles(home string, osKind OS, specs []string, hubPick *Browser) ([]Profile, error) {
	var out []Profile
	for _, spec := range specs {
		slug, profName, hasColon := strings.Cut(spec, ":")
		browser, ok := BrowserFromSlug(strings.ToLower(slug))
		if !ok {
			return nil, fmt.Errorf("%q isn't a browser mxtp knows", slug)
		}
		found := ProfilesOf(home, browser, osKind)
		var pick Profile
		picked := false
		if hasColon {
			for _, p := range found {
				if p.Name == profName || filepath.Base(p.Dir) == profName {
					pick = p
					picked = true
					break
				}
			}
		} else {
			pick, picked = defaultProfileOf(found)
		}
		if !picked {
			return nil, fmt.Errorf("no %s profile with cookies on this machine", spec)
		}
		if !hasProfileDB(out, pick.DB) {
			out = append(out, pick)
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	if hubPick != nil {
		p, ok := defaultProfileOf(ProfilesOf(home, *hubPick, osKind))
		if !ok {
			return nil, fmt.Errorf("the hub picked %s, which has no profile here", hubPick.DisplayName())
		}
		return []Profile{p}, nil
	}
	all := AllProfiles(home, osKind)
	if len(all) == 0 {
		return []Profile{}, nil
	}
	newest := all[0]
	newestTime, newestHas := newest.Modified()
	for _, p := range all[1:] {
		t, has := p.Modified()
		if has && (!newestHas || t.After(newestTime)) {
			newest = p
			newestTime = t
			newestHas = true
		}
	}
	if def, ok := defaultProfileOf(ProfilesOf(home, newest.Browser, osKind)); ok {
		return []Profile{def}, nil
	}
	return []Profile{}, nil
}

// InstalledBrowsers lists unique browsers with a profile under home, sorted in canonical Browser order.
func InstalledBrowsers(home string, osKind OS) []Browser {
	seen := make(map[Browser]struct{})
	var out []Browser
	for _, p := range AllProfiles(home, osKind) {
		if _, ok := seen[p.Browser]; !ok {
			seen[p.Browser] = struct{}{}
			out = append(out, p.Browser)
		}
	}
	slices.SortFunc(out, compareBrowserOrder)
	return out
}

// safariBinaryCookiesDomains reads ONLY the domain (url_offset) C-strings from a
// Safari .binarycookies buffer, never touching name_offset, path_offset, or value_offset.
func safariBinaryCookiesDomains(data []byte) []string {
	if len(data) < 8 || !bytes.Equal(data[:4], []byte("cook")) {
		return nil
	}
	pageCountU32 := binary.BigEndian.Uint32(data[4:8])
	pageCount := min(int(pageCountU32), maxBinaryCookiesPages)
	sizesEnd := 8 + pageCount*4
	if sizesEnd > len(data) {
		return nil
	}
	pageSizes := make([]int, pageCount)
	for i := range pageCount {
		off := 8 + i*4
		pageSizes[i] = int(binary.BigEndian.Uint32(data[off : off+4]))
	}

	seen := make(map[string]struct{})
	totalRecs := 0
	cursor := sizesEnd
	pageMagic := []byte{0x00, 0x00, 0x01, 0x00}

	for _, sz := range pageSizes {
		if sz < 0 || cursor > len(data)-sz {
			break
		}
		page := data[cursor : cursor+sz]
		cursor += sz
		if len(page) < 8 || !bytes.Equal(page[:4], pageMagic) {
			continue
		}
		nCookies := min(int(binary.LittleEndian.Uint32(page[4:8])), maxBinaryCookiesPerPage)
		if 8+nCookies*4 > len(page) {
			continue
		}
		for i := range nCookies {
			if totalRecs >= maxBinaryCookiesTotalRecs {
				goto done
			}
			totalRecs++
			offPos := 8 + i*4
			cookieOff := int(binary.LittleEndian.Uint32(page[offPos : offPos+4]))
			if cookieOff < 0 || cookieOff+20 > len(page) {
				continue
			}
			hdr := page[cookieOff : cookieOff+20]
			cookieSize := int(binary.LittleEndian.Uint32(hdr[0:4]))
			urlOff := int(binary.LittleEndian.Uint32(hdr[16:20]))
			if cookieSize <= 0 || urlOff < 20 || urlOff >= cookieSize || cookieOff+cookieSize > len(page) {
				continue
			}
			cookieSlice := page[cookieOff : cookieOff+cookieSize]
			rest := cookieSlice[urlOff:]
			nul := bytes.IndexByte(rest, 0)
			if nul < 0 {
				nul = len(rest)
			}
			if nul > 0 && nul <= MaxDomain+1 && utf8.Valid(rest[:nul]) {
				seen[string(rest[:nul])] = struct{}{}
			}
		}
	}
done:
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

func readSQLiteHostsOnly(profile Profile) []string {
	if err := safefs.CheckNoSymlinksAlong(profile.DB); err != nil {
		return nil
	}
	db, err := OpenSQLiteNoSymlinks(profile.DB)
	if err != nil {
		return nil
	}
	defer db.Close()

	var tableName, hostColName, partitionColName string
	switch profile.Browser.Family() {
	case BrowserFamilyChromium:
		tableName = "cookies"
		hostColName = "host_key"
		partitionColName = "top_frame_site_key"
	case BrowserFamilyFirefox:
		tableName = "moz_cookies"
		hostColName = "host"
		partitionColName = "originAttributes"
	case BrowserFamilySafari:
		return nil
	default:
		return nil
	}

	table, err := db.Table(tableName)
	if err != nil {
		return nil
	}
	hostCol := table.Col(hostColName)
	if hostCol < 0 {
		return nil
	}
	partitionCol := table.Col(partitionColName)
	hosts, err := db.ColumnTexts(table, hostCol, partitionCol)
	if err != nil {
		return nil
	}
	return hosts
}

// DiscoverDomains performs zero-decryption, domain-names-only discovery across
// every supported browser under home. Refuses symlinks, never touches OS keychains
// or value/encrypted_value columns, filters sensitive/blocked/internal hosts, and
// caps results at MaxDiscoveredCookieDomains.
func DiscoverDomains(home string, osKind OS, blockedHosts []string) []DiscoveredCookieDomain {
	byDomain := make(map[string]map[Browser]struct{})

	isBlocked := func(host string) bool {
		for _, blocked := range blockedHosts {
			if blocked != "" && RuleMatches(blocked, host) {
				return true
			}
		}
		return false
	}

	record := func(rawHost string, browser Browser) {
		if rawNorm, err := NormalizeDomain(strings.TrimSpace(rawHost)); err == nil && isBlocked(rawNorm) {
			return
		}
		site, ok := NormalizeDiscoveredCookieDomain(rawHost)
		if !ok || isBlocked(site) {
			return
		}
		bset, exists := byDomain[site]
		if !exists {
			bset = make(map[Browser]struct{})
			byDomain[site] = bset
		}
		bset[browser] = struct{}{}
	}

	for _, profile := range AllProfiles(home, osKind) {
		for _, rawHost := range readSQLiteHostsOnly(profile) {
			record(rawHost, profile.Browser)
		}
	}

	if osKind == OSMacOS {
		for _, rel := range safariBinaryCookiesPaths {
			path := filepath.Join(home, rel)
			if err := safefs.CheckNoSymlinksAlong(path); err != nil {
				continue
			}
			raw, err := safefs.ReadBoundedRegular(path, maxBinaryCookiesBytes)
			if err != nil {
				continue
			}
			for _, rawHost := range safariBinaryCookiesDomains(raw) {
				record(rawHost, BrowserSafari)
			}
			clear(raw)
		}
	}

	domains := make([]string, 0, len(byDomain))
	for d := range byDomain {
		domains = append(domains, d)
	}
	slices.Sort(domains)
	if len(domains) > MaxDiscoveredCookieDomains {
		domains = domains[:MaxDiscoveredCookieDomains]
	}

	out := make([]DiscoveredCookieDomain, 0, len(domains))
	for _, d := range domains {
		browsers := make([]Browser, 0, len(byDomain[d]))
		for b := range byDomain[d] {
			browsers = append(browsers, b)
		}
		slices.SortFunc(browsers, compareBrowserOrder)
		out = append(out, DiscoveredCookieDomain{
			Domain:   d,
			Browsers: browsers,
		})
	}
	return out
}

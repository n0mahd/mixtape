//go:build unix

package cookies

import "strings"

// ReadFirefox reads every non-container, non-partitioned cookie in a Firefox cookies.sqlite store.
func ReadFirefox(path string) (*Harvest, error) {
	return ReadFirefoxMatching(path, func(string) bool { return true })
}

// ReadFirefoxMatching reads cookies in a Firefox cookies.sqlite store whose normalized
// domain satisfies allowDomain.
func ReadFirefoxMatching(path string, allowDomain func(string) bool) (*Harvest, error) {
	db, err := OpenSQLite(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	t, err := db.Table("moz_cookies")
	if err != nil {
		return nil, err
	}
	hostCol := t.Col("host")
	nameCol := t.Col("name")
	valCol := t.Col("value")
	pathCol := t.Col("path")
	expiryCol := t.Col("expiry")
	secureCol := t.Col("isSecure")
	httpOnlyCol := t.Col("isHttpOnly")
	sameSiteCol := t.Col("sameSite")
	rawSameSiteCol := t.Col("rawSameSite")
	originCol := t.Col("originAttributes")

	schema := db.UserVersion()
	rows, err := db.Rows(t)
	if err != nil {
		return nil, err
	}
	defer ZeroRows(rows)

	out := &Harvest{
		Schema: schema,
		Kinds:  make(map[Kind]int),
	}

	for _, row := range rows {
		if len(row.At(originCol).Bytes()) > 0 {
			out.Skipped++
			continue
		}
		rawHost, okHost := row.At(hostCol).Text()
		if !okHost {
			out.Skipped++
			continue
		}
		domain, normErr := NormalizeDomain(rawHost)
		if normErr != nil {
			out.Skipped++
			continue
		}
		if allowDomain != nil && !allowDomain(domain) {
			out.Skipped++
			continue
		}

		isSecure := rowFlag(row, secureCol)
		rawUnset := false
		if rawSameSiteCol >= 0 {
			if rawVal, okRaw := row.At(rawSameSiteCol).Int(); okRaw && rawVal == 0 {
				rawUnset = true
			}
		}
		sameSite := SameSiteUnspecified
		if ssVal, okSS := row.At(sameSiteCol).Int(); okSS {
			switch ssVal {
			case 0:
				if isSecure && !rawUnset {
					sameSite = SameSiteNone
				}
			case 1:
				sameSite = SameSiteLax
			case 2:
				sameSite = SameSiteStrict
			}
		}

		nameText, _ := row.At(nameCol).Text()
		cpath, okPath := row.At(pathCol).Text()
		if !okPath {
			cpath = "/"
		}
		expRaw, _ := row.At(expiryCol).Int()

		meta := CookieMeta{
			Key: CookieKey{
				Domain: domain,
				Name:   nameText,
				Path:   cpath,
			},
			HostOnly:     !strings.HasPrefix(rawHost, "."),
			Secure:       isSecure,
			HTTPOnly:     rowFlag(row, httpOnlyCol),
			SameSite:     sameSite,
			Expires:      FirefoxExpiry(expRaw),
			BoundHint:    false,
			SourceScheme: SourceSchemeUnspecified,
		}
		out.Kinds[KindPlain]++
		c, okCookie := NewCookie(meta, row.At(valCol).Bytes())
		if okCookie {
			out.Cookies = append(out.Cookies, c)
		} else {
			out.Skipped++
		}
	}
	return out, nil
}

package secret

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Refusal is what the owner reads when a value is refused.
const Refusal = "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."

// Hidden is shown in place of a hidden value.
const Hidden = "••••"

// prefixes are well-known key and token format prefixes.
var prefixes = [...]string{
	"sk-",
	"sk_live_",
	"sk_test_",
	"rk_live_",
	"pk_live_",
	"ghp_",
	"gho_",
	"ghu_",
	"ghs_",
	"ghr_",
	"github_pat_",
	"glpat-",
	"xox",
	"AKIA",
	"ASIA",
	"AIza",
	"key-",
	"ya29.",
	"npm_",
	"hf_",
	// Tailscale auth and API keys.
	"tskey-",
	// An age X25519 or hybrid post-quantum identity: the hub keystore's own private key.
	"AGE-SECRET-KEY-1",
	"AGE-SECRET-KEY-PQ-1",
	// Stripe webhook signing secret.
	"whsec_",
	// SendGrid.
	"SG.",
	// Groq.
	"gsk_",
	// xAI.
	"xai-",
	// Replicate.
	"r8_",
	// PyPI upload token.
	"pypi-AgE",
	// DigitalOcean personal access token.
	"dop_v1_",
	// Linear API key.
	"lin_api_",
	// Notion integration token.
	"ntn_",
	// Supabase personal access token.
	"sbp_",
	// Shopify admin API access token.
	"shpat_",
}

var strongWords = [...]string{
	"KEY",
	"KEYS",
	"APIKEY",
	"ACCESSKEY",
	"SECRETKEY",
	"PRIVATEKEY",
	"TOKEN",
	"TOKENS",
	"AUTHTOKEN",
	"ACCESSTOKEN",
	"APITOKEN",
	"SECRET",
	"SECRETS",
	"PASSWORD",
	"PASSWORDS",
	"PASSWD",
	"PASS",
	"PWD",
	"PW",
	"PIN",
	"PASSPHRASE",
	"CRED",
	"CREDS",
	"CREDENTIAL",
	"CREDENTIALS",
	"BEARER",
	"AUTHORIZATION",
	"SIGNATURE",
	"SIG",
	"WEBHOOK",
	"HEADERS",
	"PAT",
	"OTP",
}

var strongEndings = [...]string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "APIKEY"}

var weakWords = [...]string{"AUTH", "SESSION", "COOKIE", "COOKIES", "PRIVATE", "SID"}

var shortFlags = [...]string{"-k", "-p"}

var pNotPassword = [...]string{
	"npx", "uvx", "uv", "docker", "podman", "nerdctl", "pnpm", "pnpx", "bunx", "pipx", "node",
}

const splitChars = "/?&=:,; #"

type nameHint uint8

const (
	hintNone nameHint = iota
	hintStrong
	hintWeak
)

func words(name string) []string {
	var out []string
	var word strings.Builder
	prevLower := false
	for _, c := range name {
		if !isRuneASCIIAlnum(c) {
			if word.Len() > 0 {
				out = append(out, word.String())
				word.Reset()
			}
			prevLower = false
			continue
		}
		if isRuneASCIIUpper(c) && prevLower && word.Len() > 0 {
			out = append(out, word.String())
			word.Reset()
		}
		prevLower = isRuneASCIILower(c)
		if isRuneASCIILower(c) {
			word.WriteRune(c - 'a' + 'A')
		} else {
			word.WriteRune(c)
		}
	}
	if word.Len() > 0 {
		out = append(out, word.String())
	}
	return out
}

func hint(name string) nameHint {
	ws := words(name)
	for _, w := range ws {
		if slices.Contains(strongWords[:], w) {
			return hintStrong
		}
		for _, e := range strongEndings {
			if strings.HasSuffix(w, e) {
				return hintStrong
			}
		}
	}
	for _, w := range ws {
		if slices.Contains(weakWords[:], w) {
			return hintWeak
		}
	}
	return hintNone
}

// IsName reports whether a name (env variable, header, command-line flag, URL parameter)
// says its value is a key. API_KEY, x-api-key, --auth-token, Authorization, DB_PW all do;
// --keyboard-layout and NODE_TLS_REJECT_UNAUTHORIZED do not.
func IsName(name string) bool {
	return hint(name) != hintNone
}

func plainWord(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" || len(v) > 20 {
		return false
	}
	for idx, c := range v {
		if !isRuneASCIIAlpha(c) && c != '-' && c != '_' {
			return false
		}
		if idx > 0 && isRuneASCIIUpper(c) {
			return false
		}
	}
	return true
}

func pathShaped(value string) bool {
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "$HOME/") {
		return true
	}
	if !isPath(value) {
		return false
	}
	segCount := 0
	for seg := range strings.SplitSeq(value, "/") {
		if seg == "" {
			continue
		}
		segCount++
		if isRandomPathSegment(seg) {
			return false
		}
	}
	return strings.IndexByte(value, '.') >= 0 || segCount >= 2
}

func isRandomPathSegment(seg string) bool {
	humps := 0
	var prev rune
	hasPrev := false
	for _, c := range seg {
		if hasPrev && isRuneASCIILower(prev) && isRuneASCIIUpper(c) {
			humps++
		}
		prev = c
		hasPrev = true
	}
	digit, lower, upper := classes(seg)
	return humps >= 2 || (digit && lower && upper && len(seg) >= 6)
}

func secretPair(name, value string) bool {
	h := hint(name)
	switch h {
	case hintNone:
		return false
	case hintStrong:
		trimmed := strings.TrimSpace(value)
		return trimmed != "" && !pathShaped(trimmed)
	case hintWeak:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || pathShaped(trimmed) {
			return false
		}
		return !plainWord(value)
	}
	return false
}

func randomSegment(value string) bool {
	for seg := range strings.SplitSeq(value, "/") {
		if len(seg) < 12 {
			continue
		}
		valid := true
		for _, c := range seg {
			if !isRuneASCIIAlnum(c) && c != '+' && c != '=' && c != '_' && c != '-' {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		digit, lower, upper := classes(seg)
		if lower && upper && (digit || len(seg) >= 16) {
			return true
		}
	}
	return false
}

func isPath(value string) bool {
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "$HOME/") {
		return true
	}
	return strings.HasPrefix(value, "/") &&
		!strings.ContainsAny(value, "+=") &&
		!randomSegment(value)
}

func classes(value string) (digit, lower, upper bool) {
	for _, c := range value {
		if isRuneASCIIDigit(c) {
			digit = true
		} else if isRuneASCIILower(c) {
			lower = true
		} else if isRuneASCIIUpper(c) {
			upper = true
		}
	}
	return digit, lower, upper
}

func highEntropy(token string) bool {
	n := 0
	for _, c := range token {
		if !isRuneASCIIAlnum(c) && c != '-' && c != '_' && c != '+' && c != '=' && c != '.' {
			return false
		}
		n++
	}
	if n < 20 {
		return false
	}
	digit, lower, upper := classes(token)
	if digit && (lower || upper) && ((lower && upper) || n >= 32) {
		return true
	}
	digits := 0
	letters := 0
	for _, c := range token {
		switch {
		case isRuneASCIIDigit(c):
			digits++
		case isRuneASCIILower(c):
			letters++
		default:
			return false
		}
	}
	return digits >= 4 && letters >= 4
}

func longHex(token string) bool {
	if len(token) < 20 {
		return false
	}
	hasDigit := false
	for _, c := range token {
		if !isRuneASCIIHexDigit(c) {
			return false
		}
		if isRuneASCIIDigit(c) {
			hasDigit = true
		}
	}
	return hasDigit
}

func isJWT(token string) bool {
	if !strings.HasPrefix(token, "eyJ") {
		return false
	}
	parts := 0
	for p := range strings.SplitSeq(token, ".") {
		parts++
		if parts > 3 || len(p) < 4 {
			return false
		}
		for _, c := range p {
			if !isRuneASCIIAlnum(c) && c != '-' && c != '_' {
				return false
			}
		}
	}
	return parts == 3
}

func base64Blob(value string) bool {
	if len(value) < 24 ||
		strings.HasPrefix(value, "~/") ||
		strings.HasPrefix(value, "$HOME/") ||
		strings.IndexByte(value, '.') >= 0 ||
		isPath(value) {
		return false
	}
	for _, c := range value {
		if !isRuneASCIIAlnum(c) && c != '+' && c != '/' && c != '=' && c != '_' && c != '-' {
			return false
		}
	}
	digit, lower, upper := classes(value)
	return digit && lower && upper
}

func knownPrefix(token string) bool {
	for _, x := range prefixes {
		if strings.HasPrefix(token, x) && len(token) > len(x)+6 {
			return true
		}
	}
	return false
}

func isUUID(token string) bool {
	wantLens := [5]int{8, 4, 4, 4, 12}
	idx := 0
	for p := range strings.SplitSeq(token, "-") {
		if idx >= len(wantLens) || len(p) != wantLens[idx] {
			return false
		}
		for _, c := range p {
			if !isRuneASCIIHexDigit(c) {
				return false
			}
		}
		idx++
	}
	return idx == len(wantLens)
}

func tokenSecret(token string) bool {
	t := strings.Trim(token, "\"'`()[]{}<>")
	return t != "" && !isUUID(t) && (knownPrefix(t) || isJWT(t) || longHex(t) || highEntropy(t))
}

func withoutDigests(value string) string {
	markers := [6]string{"sha256:", "sha512:", "sha1:", "git:", "commit:", "@"}
	var out strings.Builder
	out.Grow(len(value))
	lower := asciiLower(value)
	pos := 0
	for {
		restLower := lower[pos:]
		bestIdx := -1
		bestLen := 0
		for _, m := range markers {
			idx := strings.Index(restLower, m)
			if idx >= 0 && (bestIdx < 0 || idx < bestIdx || (idx == bestIdx && len(m) < bestLen)) {
				bestIdx = idx
				bestLen = len(m)
			}
		}
		if bestIdx < 0 {
			out.WriteString(value[pos:])
			return out.String()
		}
		out.WriteString(value[pos : pos+bestIdx+bestLen])
		after := value[pos+bestIdx+bestLen:]
		hexCount := 0
		for hexCount < len(after) && isASCIIHexDigit(after[hexCount]) {
			hexCount++
		}
		if hexCount >= 7 {
			pos = pos + bestIdx + bestLen + hexCount
		} else {
			pos = pos + bestIdx + bestLen
		}
	}
}

func urlUserinfo(value string) bool {
	_, rest, ok := strings.Cut(value, "://")
	if !ok {
		return false
	}
	authority := rest
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
	}
	user, _, hasAt := strings.Cut(authority, "@")
	return hasAt && user != ""
}

func namedPairs(value string) bool {
	tight := value
	for strings.Contains(tight, " =") || strings.Contains(tight, "= ") {
		tight = strings.ReplaceAll(tight, " =", "=")
		tight = strings.ReplaceAll(tight, "= ", "=")
	}
	for _, p := range splitAnyByte(tight, "?&; ,") {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		if idx := strings.LastIndexAny(k, "/:"); idx >= 0 {
			k = k[idx+1:]
		}
		v = strings.Trim(v, "\"'`")
		if secretPair(k, v) {
			return true
		}
	}
	return false
}

func splitAnyByte(s, seps string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(seps, s[i]) >= 0 {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

func anySplitPart(s, seps string, pred func(string) bool) bool {
	start := 0
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(seps, s[i]) >= 0 {
			if pred(s[start:i]) {
				return true
			}
			start = i + 1
		}
	}
	return pred(s[start:])
}

func headerPair(value string) bool {
	name, v, ok := strings.Cut(value, ":")
	if !ok {
		return false
	}
	name = strings.TrimSpace(name)
	return name != "" &&
		!strings.ContainsAny(name, "/ ") &&
		!strings.HasPrefix(v, "//") &&
		secretPair(name, v)
}

func isPEM(value string) bool {
	return strings.Contains(value, "-----BEGIN") && strings.Contains(value, "PRIVATE KEY")
}

func wordSecret(word string) bool {
	trimmed := strings.Trim(word, "\"'`()[]{}<>")
	if isPath(trimmed) {
		return anySplitPart(trimmed, splitChars, func(t string) bool {
			return knownPrefix(t) || isJWT(t)
		})
	}
	if flag, value, ok := strings.Cut(trimmed, "="); ok && strings.HasPrefix(flag, "-") {
		value = strings.Trim(value, "\"'`")
		if isPath(value) {
			return anySplitPart(flag, splitChars, tokenSecret) ||
				anySplitPart(value, splitChars, func(t string) bool {
					return knownPrefix(t) || isJWT(t)
				})
		}
	}
	return anySplitPart(trimmed, splitChars, tokenSecret)
}

// LooksLikeSecret reports whether a value on its own looks like a key or token:
// a known prefix, a JWT, long hex, base64 or random-looking text in any part of it;
// a PEM private key; a Bearer or Basic credential; credentials in a URL; a webhook URL;
// a Mixtape {secret:...} reference; or a header, query parameter or name=value whose
// name says it is a credential. Content digests and UUIDs on their own do not count.
func LooksLikeSecret(value string) bool {
	var spaced strings.Builder
	spaced.Grow(len(value))
	for _, c := range value {
		if unicode.IsSpace(c) {
			spaced.WriteByte(' ')
		} else {
			spaced.WriteRune(c)
		}
	}
	v := withoutDigests(strings.TrimSpace(spaced.String()))
	if v == "" {
		return false
	}
	lower := asciiLower(v)
	if strings.Contains(v, "{secret:") ||
		isPEM(v) ||
		urlUserinfo(v) ||
		strings.Contains(lower, "bearer ") ||
		strings.Contains(lower, "basic ") ||
		strings.HasPrefix(lower, "token ") ||
		strings.Contains(lower, "webhook") ||
		strings.Contains(lower, "://hooks.") ||
		headerPair(v) ||
		namedPairs(v) ||
		base64Blob(v) {
		return true
	}
	if isPath(v) {
		return anySplitPart(v, splitChars, func(t string) bool {
			return knownPrefix(t) || isJWT(t)
		})
	}
	return slices.ContainsFunc(strings.Fields(v), wordSecret)
}

// KeyLikeName reports whether an env variable's name is itself key-like: a secret-looking
// value, or long mixed-case text without '_'.
func KeyLikeName(name string) bool {
	_, lower, upper := classes(name)
	return LooksLikeSecret(name) || (len(name) >= 16 && lower && upper && strings.IndexByte(name, '_') < 0)
}

// InEnv reports whether an env entry holds a key: a name that is itself key-like,
// a secret-looking value, or a credential name with a literal value that isn't a path.
func InEnv(name, value string) bool {
	return KeyLikeName(name) || LooksLikeSecret(value) || secretPair(name, value)
}

type afterKind uint8

const (
	afterNothing afterKind = iota
	afterCredential
	afterUser
	afterScheme
)

type afterFlag struct {
	kind     afterKind
	portLike bool
	weak     bool
}

type commandLine struct {
	pPassword bool
}

func commandLineOf(command string) commandLine {
	base := command
	if idx := strings.LastIndexByte(command, '/'); idx >= 0 {
		base = command[idx+1:]
	}
	return commandLine{
		pPassword: !slices.Contains(pNotPassword[:], base),
	}
}

func isAuthSchemeWord(v string) bool {
	switch strings.TrimSpace(v) {
	case "bearer", "basic", "token":
		return true
	default:
		return false
	}
}

func (l commandLine) after(a string) afterFlag {
	lower := asciiLower(a)
	if a == "-u" || a == "--user" {
		return afterFlag{kind: afterUser}
	}
	if isAuthSchemeWord(lower) {
		return afterFlag{kind: afterScheme}
	}
	if _, v, ok := strings.Cut(lower, ":"); ok && isAuthSchemeWord(v) {
		return afterFlag{kind: afterScheme}
	}
	if slices.Contains(shortFlags[:], a) && (a != "-p" || l.pPassword) {
		return afterFlag{
			kind:     afterCredential,
			portLike: a == "-p",
			weak:     false,
		}
	}
	if strings.HasPrefix(a, "--") && strings.IndexByte(a, '=') < 0 {
		switch hint(a) {
		case hintStrong:
			return afterFlag{kind: afterCredential, portLike: false, weak: false}
		case hintWeak:
			return afterFlag{kind: afterCredential, portLike: false, weak: true}
		case hintNone:
			return afterFlag{kind: afterNothing}
		}
	}
	return afterFlag{kind: afterNothing}
}

func (l commandLine) attached(a string) (int, bool) {
	if name, value, ok := strings.Cut(a, "="); ok && strings.HasPrefix(name, "--") {
		var isSecret bool
		if name == "--user" {
			_, pw, hasColon := strings.Cut(value, ":")
			isSecret = hasColon && pw != ""
		} else {
			isSecret = secretPair(name, value)
		}
		if isSecret {
			return len(name) + 1, true
		}
		return 0, false
	}
	if strings.HasPrefix(a, "--") || len(a) < 3 {
		return 0, false
	}
	flag := a[:2]
	if flag != "-k" && flag != "-p" && flag != "-u" {
		return 0, false
	}
	rest := a[2:]
	start := 2
	if strings.HasPrefix(rest, "=") {
		start = 3
	}
	value := a[start:]
	var isSecret bool
	switch flag {
	case "-k":
		isSecret = len(value) >= 4 && !isPath(value)
	case "-p":
		isSecret = l.pPassword && len(value) >= 4 && !isPath(value) && !allASCIIDigits(value)
	case "-u":
		_, pw, hasColon := strings.Cut(value, ":")
		isSecret = hasColon && pw != ""
	}
	if isSecret {
		return start, true
	}
	return 0, false
}

func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isASCIIDigit(s[i]) {
			return false
		}
	}
	return true
}

func hides(flag afterFlag, a string) bool {
	if flag.kind == afterNothing {
		return false
	}
	if strings.HasPrefix(a, "-") {
		return false
	}
	switch flag.kind {
	case afterNothing:
		return false
	case afterCredential:
		return !pathShaped(a) &&
			(!flag.portLike || !allASCIIDigits(a)) &&
			(!flag.weak || !plainWord(a))
	case afterUser:
		_, pw, ok := strings.Cut(a, ":")
		return ok && pw != ""
	case afterScheme:
		return strings.TrimSpace(a) != ""
	}
	return false
}

// InCommand reports whether a command line holds a key: any argument that looks secret,
// the value after a credential flag (--api-key VALUE, -k VALUE, -u user:pass, Bearer TOKEN),
// or one written onto its flag (--token=VALUE, -kVALUE). Pass command == "" when unknown.
func InCommand(command string, args []string) bool {
	line := commandLineOf(command)
	flag := afterFlag{kind: afterNothing}
	for _, a := range args {
		if _, ok := line.attached(a); ok || LooksLikeSecret(a) || hides(flag, a) {
			return true
		}
		flag = line.after(a)
	}
	return false
}

// InArgs calls InCommand without knowing the command.
func InArgs(args []string) bool {
	return InCommand("", args)
}

// MaskCommand returns args with every secret replaced by Hidden: secret-looking values,
// the value after a credential flag, and a value written onto its flag (keeping the flag).
func MaskCommand(command string, args []string) []string {
	line := commandLineOf(command)
	out := make([]string, 0, len(args))
	flag := afterFlag{kind: afterNothing}
	for _, a := range args {
		if hides(flag, a) {
			flag = afterFlag{kind: afterNothing}
			out = append(out, Hidden)
			continue
		}
		if start, ok := line.attached(a); ok {
			out = append(out, a[:start]+Hidden)
		} else if LooksLikeSecret(a) {
			out = append(out, Hidden)
		} else {
			out = append(out, a)
		}
		flag = line.after(a)
	}
	return out
}

// MaskArgs calls MaskCommand without knowing the command.
func MaskArgs(args []string) []string {
	return MaskCommand("", args)
}

// ---------------------------------------------------------------- hook commands

// MaskSecrets hides values that look like credentials in a command line before it is shown:
// NAME=value where the name mentions a key, token, secret or password, the word after
// Bearer, and long opaque strings.
func MaskSecrets(command string) string {
	hints := [6]string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "AUTH"}
	wordsSlice := strings.Split(command, " ")
	out := make([]string, 0, len(wordsSlice))
	afterBearer := false
	for _, word := range wordsSlice {
		bare := strings.Trim(word, "\"'")
		masked := ""
		hasMasked := false
		if afterBearer && bare != "" {
			masked = Hidden
			hasMasked = true
		} else if name, value, ok := strings.Cut(bare, "="); ok && value != "" && containsAnyUpperHint(name, hints[:]) {
			masked = name + "=" + Hidden
			hasMasked = true
		} else if isLongOpaqueToken(bare) {
			masked = Hidden
			hasMasked = true
		}
		afterBearer = equalASCIIFold(bare, "bearer")
		if hasMasked {
			out = append(out, masked)
		} else {
			out = append(out, word)
		}
	}
	return strings.Join(out, " ")
}

func containsAnyUpperHint(name string, hints []string) bool {
	upper := strings.ToUpper(name)
	for _, h := range hints {
		if strings.Contains(upper, h) {
			return true
		}
	}
	return false
}

func isLongOpaqueToken(bare string) bool {
	if len(bare) < 24 || strings.IndexByte(bare, '/') >= 0 {
		return false
	}
	hasDigit := false
	hasAlpha := false
	for _, c := range bare {
		if !isRuneASCIIAlnum(c) && c != '-' && c != '_' && c != '+' && c != '/' && c != '=' && c != '.' {
			return false
		}
		if isRuneASCIIDigit(c) {
			hasDigit = true
		}
		if isRuneASCIIAlpha(c) {
			hasAlpha = true
		}
	}
	return hasDigit && hasAlpha
}

// InScript reports whether a script's text holds a key, token, or password.
func InScript(text string) bool {
	_, ok := FirstLine(text)
	return ok
}

// FirstLine returns the first 1-based line number of text that holds a secret, if any.
func FirstLine(text string) (int, bool) {
	ls := Lines(text)
	if len(ls) == 0 {
		return 0, false
	}
	return ls[0], true
}

// nextLine mirrors Rust's str::lines() exact line splitting semantics:
// empty input yields 0 lines; each '\n'-terminated line strips one preceding '\r';
// a final unterminated segment is yielded verbatim.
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

func isShellShebang(text string) bool {
	first, _, ok := nextLine(text)
	if !ok || !strings.HasPrefix(first, "#!") {
		return false
	}
	shells := [5]string{"sh", "bash", "zsh", "dash", "ksh"}
	return anySplitPart(first, "/ ", func(w string) bool {
		return slices.Contains(shells[:], w)
	})
}

// Lines returns every 1-based line number (in ascending order, each once) that holds a secret.
func Lines(text string) []int {
	shell := isShellShebang(text)
	var found []int

	rest := text
	i := 0
	for {
		line, rem, ok := nextLine(rest)
		if !ok {
			break
		}
		next, _, hasNext := nextLine(rem)
		if privateKeyBlock(line, next, hasNext) {
			found = append(found, i+1)
		}
		rest = rem
		i++
	}

	forEachLogicalLine(text, func(n int, line string) {
		if secretInLine(line, shell) {
			found = append(found, n)
		}
	})

	slices.Sort(found)
	return slices.Compact(found)
}

func expansionDefault(line string, shell bool) bool {
	ops := [4]string{":-", ":=", "-", "="}
	const needle = "${"
	for off := 0; off <= len(line)-len(needle); {
		idx := strings.Index(line[off:], needle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(needle)

		rest := line[pos+len(needle):]
		nameLen := 0
		for nameLen < len(rest) && (isASCIIAlnum(rest[nameLen]) || rest[nameLen] == '_') {
			nameLen++
		}
		name := rest[:nameLen]
		after := rest[nameLen:]
		var def string
		matchedOp := false
		for _, op := range ops {
			if d, ok := strings.CutPrefix(after, op); ok {
				def = d
				matchedOp = true
				break
			}
		}
		if !matchedOp {
			continue
		}
		end := strings.IndexByte(def, '}')
		if end < 0 {
			continue
		}
		if name != "" && secretKeyName(name) && literalValue(def[:end], '\'', true, shell, words(name)) {
			return true
		}
	}
	return false
}

func isBase64Body(t string) bool {
	t = strings.TrimLeft(strings.TrimSpace(t), "\"'")
	if len(t) < 4 {
		return false
	}
	count := 0
	for _, c := range t {
		if count >= 16 {
			break
		}
		if !isRuneASCIIAlnum(c) && c != '+' && c != '/' && c != '=' {
			return false
		}
		count++
	}
	return true
}

func privateKeyBlock(line, next string, hasNext bool) bool {
	const needle = "-----BEGIN "
	for off := 0; off <= len(line)-len(needle); {
		idx := strings.Index(line[off:], needle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(needle)

		rest := line[pos+len(needle):]
		kindLen := 0
		for kindLen < len(rest) && (isASCIIUpper(rest[kindLen]) || rest[kindLen] == ' ') {
			kindLen++
		}
		kind := rest[:kindLen]
		after := rest[kindLen:]
		isHeader := (strings.HasSuffix(kind, "PRIVATE KEY") || strings.HasSuffix(kind, "PRIVATE KEY BLOCK")) &&
			strings.HasPrefix(after, "-----")
		if !isHeader {
			continue
		}
		tail := after[len("-----"):]
		if inlineTail, ok := strings.CutPrefix(tail, `\n`); ok && isBase64Body(inlineTail) {
			return true
		}
		if strings.Trim(strings.TrimSpace(tail), "\"'`") == "" && hasNext && isBase64Body(next) {
			return true
		}
	}
	return false
}

type wsRun struct {
	start int
	end   int
}

func forEachLogicalLine(text string, visit func(n int, line string)) {
	joints := [4]string{`" + "`, `' + '`, `"+"`, `'+'`}
	emit := func(n int, l string) {
		if strings.IndexByte(l, '+') >= 0 {
			for _, joint := range joints {
				if strings.Contains(l, joint) {
					l = strings.ReplaceAll(l, joint, "")
				}
			}
		}
		visit(n, l)
	}

	hasCurrent := false
	currentN := 0
	currentStr := ""
	usingBuf := false
	var buf []byte
	var wsRuns []wsRun
	trimmedLen := 0
	hasOpenParen := false
	hasCloseParen := false
	open := false

	emitCurrent := func() {
		if usingBuf {
			emit(currentN, string(buf))
			usingBuf = false
		} else {
			emit(currentN, currentStr)
		}
	}

	rest := text
	i := 0
	for {
		raw, rem, ok := nextLine(rest)
		if !ok {
			break
		}
		rest = rem
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimLeftFunc(line, unicode.IsSpace)
		continues := open && len(t) > 0 && (t[0] == '"' || t[0] == '\'')
		if continues && hasCurrent {
			if !usingBuf {
				buf = append(buf[:0], currentStr...)
				usingBuf = true
			}
			q := t[0]
			seg := t
			if len(buf) > 0 && buf[len(buf)-1] == q {
				buf = buf[:len(buf)-1]
				pos := len(buf)
				for pos > 0 {
					if len(wsRuns) > 0 && wsRuns[len(wsRuns)-1].end == pos {
						pos = wsRuns[len(wsRuns)-1].start
						wsRuns = wsRuns[:len(wsRuns)-1]
						continue
					}
					r, size := utf8.DecodeLastRune(buf[:pos])
					if !unicode.IsSpace(r) {
						break
					}
					pos -= size
				}
				if pos < len(buf) {
					wsRuns = append(wsRuns, wsRun{start: pos, end: len(buf)})
				}
				trimmedLen = pos
				seg = t[1:]
			}
			oldLen := len(buf)
			buf = append(buf, seg...)
			segTrimmed := len(strings.TrimRightFunc(seg, unicode.IsSpace))
			if segTrimmed > 0 {
				trimmedLen = oldLen + segTrimmed
				if segTrimmed < len(seg) {
					wsRuns = append(wsRuns, wsRun{start: trimmedLen, end: len(buf)})
				}
			} else if len(seg) > 0 {
				if len(wsRuns) > 0 && wsRuns[len(wsRuns)-1].end == oldLen {
					wsRuns[len(wsRuns)-1].end = len(buf)
				} else {
					wsRuns = append(wsRuns, wsRun{start: oldLen, end: len(buf)})
				}
			}
			if strings.IndexByte(seg, ')') >= 0 {
				hasCloseParen = true
			}
			open = trimmedLen > 0 &&
				(buf[trimmedLen-1] == '"' || buf[trimmedLen-1] == '\'') &&
				hasOpenParen && !hasCloseParen
		} else {
			if hasCurrent {
				emitCurrent()
			}
			hasCurrent = true
			currentN = i + 1
			currentStr = line
			usingBuf = false
			trimmedLen = len(strings.TrimRightFunc(line, unicode.IsSpace))
			wsRuns = wsRuns[:0]
			if trimmedLen < len(line) {
				wsRuns = append(wsRuns, wsRun{start: trimmedLen, end: len(line)})
			}
			hasOpenParen = strings.IndexByte(line, '(') >= 0
			hasCloseParen = strings.IndexByte(line, ')') >= 0
			open = trimmedLen > 0 &&
				(line[trimmedLen-1] == '"' || line[trimmedLen-1] == '\'') &&
				hasOpenParen && !hasCloseParen
		}
		i++
	}
	if hasCurrent {
		emitCurrent()
	}
}

var (
	hookNeedles   = NewNeedles("hook")
	schemeNeedles = NewNeedles("bearer ", "basic ", "authorization:")
	nameNeedles   = NewNeedles(
		"key",
		"token",
		"secret",
		"pass",
		"pw",
		"pin",
		"cred",
		"bearer",
		"authorization",
		"sig",
		"webhook",
		"headers",
		"pat",
		"otp",
	)
)

func isCommentLine(line string) bool {
	t := strings.TrimLeftFunc(line, unicode.IsSpace)
	return (strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "#!")) ||
		strings.HasPrefix(t, "//") ||
		strings.HasPrefix(t, "/*") ||
		strings.HasPrefix(t, "* ") ||
		strings.HasPrefix(t, "-- ")
}

func secretInLine(line string, shell bool) bool {
	comment := isCommentLine(line)
	shaped := (hookNeedles.InText(line) && webhookURL(line)) ||
		botToken(line) ||
		hasShapedTokenWord(line)
	if shaped || comment {
		return shaped
	}
	return passwordInURL(line) ||
		expansionDefault(line, shell) ||
		(schemeNeedles.InText(line) && schemeLiteral(line)) ||
		((strings.Contains(line, "-u") || strings.Contains(line, "-p")) && commandCredential(line)) ||
		(strings.IndexByte(line, '(') >= 0 && ContainsSquashed(line, "auth=(") && authTuple(line, shell)) ||
		assignedLiteral(line, shell)
}

func webhookURL(line string) bool {
	lower := asciiLower(line)
	if strings.Contains(lower, "hooks.slack.com/services/") || strings.Contains(lower, "/api/webhooks/") {
		return true
	}
	const needle = "://"
	for off := 0; off <= len(lower)-len(needle); {
		idx := strings.Index(lower[off:], needle)
		if idx < 0 {
			break
		}
		pos := off + idx

		url := line[pos:]
		end := strings.IndexFunc(url, func(c rune) bool {
			return unicode.IsSpace(c) || c == '"' || c == '\'' || c == '`'
		})
		if end < 0 {
			end = len(url)
		}
		off = pos + end

		seenWebhook := false
		for segStart := pos; segStart < pos+end; {
			slash := strings.IndexByte(lower[segStart:pos+end], '/')
			var segEnd int
			if slash < 0 {
				segEnd = pos + end
			} else {
				segEnd = segStart + slash
			}
			segLower := lower[segStart:segEnd]
			if seenWebhook && len(segLower) >= 8 && hasASCIIDigit(segLower) && hasASCIIAlpha(segLower) {
				return true
			}
			if !seenWebhook && strings.Contains(segLower, "webhook") {
				seenWebhook = true
			}
			if slash < 0 {
				break
			}
			segStart = segEnd + 1
		}
	}
	return false
}

func hasASCIIDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if isASCIIDigit(s[i]) {
			return true
		}
	}
	return false
}

func hasASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if isASCIIAlpha(s[i]) {
			return true
		}
	}
	return false
}

func hasShapedTokenWord(line string) bool {
	start := -1
	for i := 0; i <= len(line); i++ {
		var part bool
		if i < len(line) {
			c := line[i]
			part = isASCIIAlnum(c) || c == '_' || c == '-' || c == '.'
		}
		if part {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			s := start
			start = -1
			variable := s > 0 && (line[s-1] == '$' || (line[s-1] == '{' && s > 1 && line[s-2] == '$'))
			if !variable {
				w := line[s:i]
				if len(w) >= 14 && (knownToken(w) || isJWT(w)) {
					return true
				}
			}
		}
	}
	return false
}

func knownToken(word string) bool {
	word = strings.TrimRight(word, ".")
	for _, p := range prefixes {
		rest, ok := strings.CutPrefix(word, p)
		if !ok {
			continue
		}
		if p == "AKIA" || p == "ASIA" {
			if len(rest) != 16 {
				continue
			}
			valid := true
			for i := 0; i < len(rest); i++ {
				if !isASCIIUpper(rest[i]) && !isASCIIDigit(rest[i]) {
					valid = false
					break
				}
			}
			if valid {
				return true
			}
			continue
		}
		if len(rest) < 12 {
			continue
		}
		digitRun := false
		for i := 0; i+2 < len(rest); i++ {
			if isASCIIDigit(rest[i]) && isASCIIDigit(rest[i+1]) && isASCIIDigit(rest[i+2]) {
				digitRun = true
				break
			}
		}
		hasUpper := false
		for i := 0; i < len(rest); i++ {
			if isASCIIUpper(rest[i]) {
				hasUpper = true
				break
			}
		}
		random := digitRun || hasUpper || len(rest) >= 24
		if random && strings.Count(rest, "_") <= 1 && !isFiller(rest) {
			return true
		}
	}
	return false
}

func isFiller(rest string) bool {
	var seen [256]bool
	count := 0
	for i := 0; i < len(rest); i++ {
		b := rest[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if !seen[b] {
			seen[b] = true
			count++
			if count >= 6 {
				return false
			}
		}
	}
	return true
}

func passwordInURL(line string) bool {
	const needle = "://"
	for off := 0; off <= len(line)-len(needle); {
		idx := strings.Index(line[off:], needle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(needle)

		rest := line[pos+len(needle):]
		end := strings.IndexFunc(rest, func(c rune) bool {
			return unicode.IsSpace(c) || c == '/' || c == '"' || c == '\'' || c == '?' || c == '#' || c == '`'
		})
		if end < 0 {
			end = len(rest)
		}
		seg := rest[:end]
		atIdx := strings.LastIndexByte(seg, '@')
		if atIdx < 0 {
			continue
		}
		info := seg[:atIdx]
		_, pw, ok := strings.Cut(info, ":")
		if ok && pw != "" && pw[0] != '$' && pw[0] != '{' && pw[0] != '<' && pw[0] != '%' {
			return true
		}
	}
	return false
}

func botToken(line string) bool {
	for i := 0; i < len(line); i++ {
		if line[i] != ':' {
			continue
		}
		digits := 0
		for j := i - 1; j >= 0 && isASCIIDigit(line[j]); j-- {
			digits++
		}
		if digits < 8 || digits > 10 {
			continue
		}
		beforeOK := i == digits ||
			!isASCIIAlnum(line[i-digits-1]) ||
			strings.HasSuffix(line[:i-digits], "/bot")
		if !beforeOK {
			continue
		}
		after := 0
		for j := i + 1; j < len(line); j++ {
			c := line[j]
			if isASCIIAlnum(c) || c == '_' || c == '-' {
				after++
			} else {
				break
			}
		}
		if after < 30 {
			continue
		}
		token := line[i+1 : i+1+after]
		gitSHA := len(token) == 40
		if gitSHA {
			for j := 0; j < len(token); j++ {
				c := token[j]
				if !isASCIIDigit(c) && (c < 'a' || c > 'f') {
					gitSHA = false
					break
				}
			}
		}
		if !gitSHA {
			return true
		}
	}
	return false
}

func isEnvName(v string) bool {
	if strings.IndexByte(v, '_') < 0 {
		return false
	}
	for i := 0; i < len(v); i++ {
		b := v[i]
		if !isASCIIUpper(b) && !isASCIIDigit(b) && b != '_' {
			return false
		}
	}
	return true
}

// firstHeaderFlagEnd returns the earliest byte offset pos in line at which
// strings.Fields(line[:pos]) contains a curl-style -H or --header token
// (matching exact boundary semantics for any valid bearer match position),
// or -1 if no such token exists.
func firstHeaderFlagEnd(line string) int {
	for i := 0; i < len(line); {
		b := line[i]
		if b < utf8.RuneSelf {
			if b == ' ' || b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r' {
				i++
				continue
			}
		} else {
			r, size := utf8.DecodeRuneInString(line[i:])
			if unicode.IsSpace(r) {
				i += size
				continue
			}
		}

		start := i
		for i < len(line) {
			b := line[i]
			if b < utf8.RuneSelf {
				if b == ' ' || b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r' {
					break
				}
				i++
			} else {
				r, size := utf8.DecodeRuneInString(line[i:])
				if unicode.IsSpace(r) {
					break
				}
				i += size
			}
		}
		tok := line[start:i]
		switch {
		case tok == "-H":
			return i
		case strings.HasPrefix(tok, `-H"`), strings.HasPrefix(tok, `-H'`):
			return start + 3
		case equalASCIIFold(tok, "--header"):
			return i
		case len(tok) >= 9 && equalASCIIFold(tok[:9], "--header="):
			return start + 9
		}
	}
	return -1
}

func schemeLiteral(line string) bool {
	lower := asciiLower(line)
	valueAt := func(at int) string {
		rest := line[at:]
		end := strings.IndexFunc(rest, func(c rune) bool {
			return unicode.IsSpace(c) || c == '"' || c == '\'' || c == '`' || c == ','
		})
		if end < 0 {
			return rest
		}
		return rest[:end]
	}
	usable := func(v string) bool {
		return v == "" || (v[0] != '$' && v[0] != '{' && v[0] != '<' && v[0] != '%' && v[0] != '+')
	}
	keyish := func(v string) bool {
		return usable(v) &&
			len(v) >= 8 &&
			(hasASCIIDigit(v) || len(v) >= 20 || strings.IndexByte(v, '=') >= 0)
	}

	const bearerNeedle = "bearer "
	authIdx := -2
	headerIdx := -2
	for off := 0; off <= len(lower)-len(bearerNeedle); {
		idx := strings.Index(lower[off:], bearerNeedle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(bearerNeedle)

		hasBefore := pos > 0
		var before byte
		if hasBefore {
			before = line[pos-1]
			if isASCIIAlnum(before) || before == '_' {
				continue
			}
		}
		raw := valueAt(pos + len(bearerNeedle))
		v := strings.TrimRight(raw, ".;:)]}")
		if len(v) < 6 || !usable(v) || isEnvName(v) || isPlaceholder(v) {
			continue
		}
		if authIdx == -2 {
			authIdx = strings.Index(lower, "authorization:")
			headerIdx = firstHeaderFlagEnd(line)
		}
		headerFlag := headerIdx >= 0 && headerIdx <= pos
		closeIdx := pos + len(bearerNeedle) + len(raw)
		quotedAuth := hasBefore &&
			(before == '"' || before == '\'') &&
			strings.HasPrefix(line[pos:], "Bearer ") &&
			closeIdx < len(line) &&
			line[closeIdx] == before
		authContext := (authIdx >= 0 && authIdx+len("authorization:") <= pos) || headerFlag || quotedAuth

		hasDigit := hasASCIIDigit(v)
		hasLower := false
		hasUpperAfterFirst := false
		for j := 0; j < len(v); j++ {
			if isASCIILower(v[j]) {
				hasLower = true
			}
			if j > 0 && isASCIIUpper(v[j]) {
				hasUpperAfterFirst = true
			}
		}
		mixedCase := hasLower && hasUpperAfterFirst
		tokenShape := hasDigit ||
			mixedCase ||
			(len(v) >= 8 && strings.ContainsAny(v, ".-_=")) ||
			len(v) >= 20
		if authContext || tokenShape {
			return true
		}
	}

	const basicNeedle = "basic "
	for off := 0; off <= len(lower)-len(basicNeedle); {
		idx := strings.Index(lower[off:], basicNeedle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(basicNeedle)
		if keyish(valueAt(pos + len(basicNeedle))) {
			return true
		}
	}

	const authNeedle = "authorization:"
	for off := 0; off <= len(lower)-len(authNeedle); {
		idx := strings.Index(lower[off:], authNeedle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(authNeedle)
		rest := strings.TrimLeftFunc(lower[pos+len(authNeedle):], unicode.IsSpace)
		skipped := len(lower) - len(rest)
		if strings.HasPrefix(rest, "token ") && keyish(valueAt(skipped+len("token "))) {
			return true
		}
	}

	return false
}

func shellWords(line string) []string {
	fields := strings.Fields(line)
	for i, w := range fields {
		fields[i] = strings.Trim(w, "\"'")
	}
	return fields
}

func commandCredential(line string) bool {
	ws := shellWords(line)
	literal := func(v string) bool {
		return len(v) >= 4 &&
			strings.IndexByte(v, '$') < 0 &&
			v[0] != '{' && v[0] != '<'
	}
	userPass := func(v string) bool {
		_, pw, ok := strings.Cut(v, ":")
		return ok && literal(pw)
	}
	base := func(w string) string {
		if idx := strings.LastIndexByte(w, '/'); idx >= 0 {
			return w[idx+1:]
		}
		return w
	}
	mysql := false
	sshpass := false
	for _, w := range ws {
		b := base(w)
		if strings.HasPrefix(b, "mysql") {
			mysql = true
		}
		if b == "sshpass" {
			sshpass = true
		}
	}
	for i, w := range ws {
		next := ""
		if i+1 < len(ws) {
			next = ws[i+1]
		}
		switch {
		case w == "-u" || w == "--user":
			if userPass(next) {
				return true
			}
		case w == "-p" && sshpass:
			if literal(next) {
				return true
			}
		case strings.HasPrefix(w, "--user="):
			if userPass(w[len("--user="):]) {
				return true
			}
		case mysql && strings.HasPrefix(w, "-p") && len(w) > 2:
			if literal(w[2:]) {
				return true
			}
		}
	}
	return false
}

func authTuple(line string, shell bool) bool {
	var tightBuilder strings.Builder
	tightBuilder.Grow(len(line))
	for _, c := range line {
		if !unicode.IsSpace(c) {
			tightBuilder.WriteRune(c)
		}
	}
	tight := tightBuilder.String()
	const needle = "auth=("
	for off := 0; off <= len(tight)-len(needle); {
		idx := strings.Index(tight[off:], needle)
		if idx < 0 {
			break
		}
		pos := off + idx
		off = pos + len(needle)
		rest := tight[pos+len(needle):]
		literals := quotedLiterals(rest)
		if len(literals) >= 2 && literalValue(literals[1].value, literals[1].quote, true, shell, nil) {
			return true
		}
	}
	return false
}

type quotedLit struct {
	quote byte
	value string
}

func quotedLiterals(text string) []quotedLit {
	var out []quotedLit
	rest := text
	for {
		idx := strings.IndexAny(rest, "\"'`")
		if idx < 0 {
			break
		}
		q := rest[idx]
		after := rest[idx+1:]
		end := strings.IndexByte(after, q)
		if end < 0 {
			break
		}
		out = append(out, quotedLit{quote: q, value: after[:end]})
		rest = after[end+1:]
	}
	return out
}

var describes = [...]string{
	"RE", "REGEX", "PATTERN", "GLOB", "TOKENS", "DISPLAY", "STORE", "MODE", "VAR", "ENV", "NAME",
	"NAMES", "FIELD", "PATH", "FILE", "DIR", "URL", "URI", "ENDPOINT", "PREFIX", "LEN", "LENGTH",
	"SIZE", "COUNT", "TYPE", "FORMAT", "FMT", "PROMPT", "LABEL", "ID", "ARN",
}

var lookupWords = [...]string{
	"CACHE",
	"SORT",
	"PRIMARY",
	"FOREIGN",
	"HOT",
	"DICT",
	"MAP",
	"LOOKUP",
	"PARTITION",
	"ROUTING",
	"OBJECT",
	"ROW",
	"LOCALE",
	"IDEMPOTENCY",
	"DEDUP",
	"UNIQUE",
}

var idLike = [...]string{
	"HASH", "SHA", "SHA1", "SHA256", "SHA512", "DIGEST", "CHECKSUM", "ID", "SESSION", "UUID",
	"GUID", "ETAG", "COMMIT", "REF", "REV", "REVISION", "HEAD", "TREE", "BLOB", "OID",
}

func mayNameASecret(name string) bool {
	return nameNeedles.InText(name)
}

func secretKeyName(name string) bool {
	alone := [6]string{"KEY", "KEYS", "HEADERS", "PAT", "PIN", "SIG"}
	ws := words(name)
	if len(ws) == 0 {
		return false
	}
	last := ws[len(ws)-1]
	if hint(name) != hintStrong {
		return false
	}
	if len(ws) == 1 && slices.Contains(alone[:], ws[0]) {
		return false
	}
	if slices.Contains(describes[:], last) {
		return false
	}
	for _, w := range ws {
		if slices.Contains(lookupWords[:], w) {
			return false
		}
	}
	return true
}

func expandsInShell(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] == '$' && (i == 0 || v[i-1] != '\\') && i+1 < len(v) {
			c := v[i+1]
			if isASCIIAlnum(c) || c == '_' || c == '@' || c == '*' || c == '#' || c == '?' || c == '!' || c == '$' {
				return true
			}
		}
	}
	return false
}

func expandsAnywhere(v string) bool {
	if strings.Contains(v, "${") || strings.Contains(v, "$(") {
		return true
	}
	for i := 0; i < len(v); i++ {
		if v[i] != '$' || (i > 0 && v[i-1] == '\\') || i+1 >= len(v) {
			continue
		}
		first := v[i+1]
		if !isASCIIUpper(first) && first != '_' {
			continue
		}
		allNonLower := true
		for j := i + 1; j < len(v); j++ {
			c := v[j]
			if !isASCIIAlnum(c) && c != '_' {
				break
			}
			if isASCIILower(c) {
				allNonLower = false
				break
			}
		}
		if allNonLower {
			return true
		}
	}
	return false
}

func placeholderInBraces(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] != '{' {
			continue
		}
		inner := v[i+1:]
		end := strings.IndexByte(inner, '}')
		if end <= 0 {
			continue
		}
		seg := inner[:end]
		first, _ := utf8.DecodeRuneInString(seg)
		if (isUnicodeAlphabetic(first) || first == '_') && strings.IndexFunc(seg, unicode.IsSpace) < 0 {
			return true
		}
	}
	return false
}

func isPlaceholder(v string) bool {
	if len(v) >= 4 {
		first, _ := utf8.DecodeRuneInString(v)
		allSame := true
		for _, c := range v {
			if c != first {
				allSame = false
				break
			}
		}
		if allSame {
			return true
		}
	}
	lower := asciiLower(v)
	pats := [12]string{
		"your",
		"replace",
		"changeme",
		"change_me",
		"change-me",
		"placeholder",
		"xxxx",
		"todo",
		"dummy",
		"redacted",
		"_here",
		"-here",
	}
	for _, p := range pats {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func regexShaped(v string) bool {
	if strings.HasPrefix(v, "^") {
		return true
	}
	direct := [7]string{"[^", "(?", ")?", `\"`, `\d`, `\w`, `\s`}
	for _, r := range direct {
		if strings.Contains(v, r) {
			return true
		}
	}
	if strings.IndexByte(v, '[') >= 0 {
		bracketed := [6]string{"]{", "]+", "]*", "A-Z", "a-z", "0-9"}
		for _, r := range bracketed {
			if strings.Contains(v, r) {
				return true
			}
		}
	}
	return false
}

func literalValue(value string, quote byte, hasQuote bool, shell bool, name []string) bool {
	v := value
	if !hasQuote {
		v = strings.TrimSpace(value)
	}
	lower := asciiLower(v)
	reference := (len(v) > 0 && (v[0] == '{' || v[0] == '<' || v[0] == '%' || v[0] == '@')) ||
		strings.Contains(v, "{{") ||
		expandsAnywhere(v) ||
		(shell && (!hasQuote || quote != '\'') && expandsInShell(v)) ||
		(!hasQuote && (strings.HasPrefix(v, "$") || strings.ContainsAny(v, ".([{")))
	if reference {
		return false
	}

	allLowerOrSym := true
	allDigitOrDot := true
	for i := 0; i < len(v); i++ {
		b := v[i]
		if !isASCIILower(b) && b != '_' && b != '.' {
			allLowerOrSym = false
		}
		if !isASCIIDigit(b) && b != '.' {
			allDigitOrDot = false
		}
	}
	plain := len(v) < 6 ||
		strings.IndexFunc(v, unicode.IsSpace) >= 0 ||
		allLowerOrSym ||
		allDigitOrDot ||
		lower == "none" ||
		lower == "null" ||
		lower == "nil" ||
		lower == "true" ||
		lower == "false" ||
		lower == "undefined"
	if plain {
		return false
	}

	templateMarkers := [8]string{"%d", "%s", "%r", "%i", "%f", "%(", "{}", "{0}"}
	for _, t := range templateMarkers {
		if strings.Contains(v, t) {
			return false
		}
	}
	if placeholderInBraces(v) || (strings.HasPrefix(v, "(") && strings.HasSuffix(v, ")")) {
		return false
	}
	if isPlaceholder(v) || isEnvName(v) {
		return false
	}
	if strings.Contains(v, "://") || pathShaped(v) || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../") {
		return false
	}
	digests := [4]string{"sha1:", "sha256:", "sha512:", "md5:"}
	for _, d := range digests {
		if strings.HasPrefix(lower, d) {
			return false
		}
	}
	idNamed := false
	for _, w := range name {
		if slices.Contains(idLike[:], w) {
			idNamed = true
			break
		}
	}
	if idNamed {
		allHex := len(v) >= 32
		if allHex {
			for i := 0; i < len(v); i++ {
				if !isASCIIHexDigit(v[i]) {
					allHex = false
					break
				}
			}
		}
		if allHex || isUUID(v) {
			return false
		}
	}
	return !regexShaped(v)
}

func isIdentByte(c byte) bool {
	return isASCIIAlnum(c) || c == '_' || c == '-'
}

func trimPrefixRepeated(s, prefix string) string {
	for strings.HasPrefix(s, prefix) {
		s = s[len(prefix):]
	}
	return s
}

func assignedLiteral(line string, shell bool) bool {
	if !strings.ContainsAny(line, "=:") {
		return false
	}
	return assignedLiteralScan(line, shell, true)
}

func assignedLiteralScan(line string, shell bool, usePrefilter bool) bool {
	firstWord := trimPrefixRepeated(strings.TrimLeftFunc(line, unicode.IsSpace), "- ")
	i := 0
	for i < len(line) {
		if !isIdentByte(line[i]) {
			i++
			continue
		}
		start := i
		for i < len(line) && isIdentByte(line[i]) {
			i++
		}
		name := line[start:i]
		if usePrefilter && !mayNameASecret(name) {
			continue
		}
		if !secretKeyName(name) {
			continue
		}
		ws := words(name)
		opened := start > 0 && (line[start-1] == '"' || line[start-1] == '\'')
		j := i
		closed := j < len(line) && (line[j] == '"' || line[j] == '\'')
		if closed {
			j++
			k := j
			for k < len(line) && (line[k] == ' ' || line[k] == '\t') {
				k++
			}
			if k < len(line) && line[k] == ']' {
				j = k + 1
			}
		}
		spaced := j < len(line) && (line[j] == ' ' || line[j] == '\t')
		for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
			j++
		}
		if j >= len(line) {
			continue
		}
		var op, at int
		b0 := line[j]
		hasNext := j+1 < len(line)
		var b1 byte
		if hasNext {
			b1 = line[j+1]
		}
		switch {
		case b0 == '=' && hasNext && b1 == '=':
			continue
		case b0 == ':' && hasNext && b1 == ':':
			continue
		case b0 == ':' && hasNext && b1 == '=':
			op, at = 2, j
		case b0 == '=' && j > 0 && (line[j-1] == '!' || line[j-1] == '<' || line[j-1] == '>'):
			continue
		case b0 == '=' || b0 == ':':
			op, at = 1, j
		default:
			continue
		}
		if eq, ok := typedAssignEq(line, at, op); ok {
			op, at = 1, eq
		}
		colon := line[at] == ':'
		header := colon && opened && !closed
		yaml := colon && !opened && strings.HasPrefix(firstWord, name)
		shellStyle := !spaced && line[at] == '='
		bare := bareNone
		if yaml {
			bare = bareYAML
		} else if shellStyle {
			bare = bareShell
		}
		if valueAfter(line, at+op, shell, ws, bare, header) {
			return true
		}
	}
	return false
}

type bareKind uint8

const (
	bareNone bareKind = iota
	bareShell
	bareYAML
)

func yamlProse(token, after string) bool {
	proseFollow, _ := strings.CutPrefix(after, ",")
	if proseFollow == "" {
		return false
	}
	firstFollow, _ := utf8.DecodeRuneInString(proseFollow)
	if !unicode.IsSpace(firstFollow) {
		return false
	}
	next := strings.TrimLeftFunc(proseFollow, unicode.IsSpace)
	if next == "" || strings.HasPrefix(next, "#") {
		return false
	}
	if token == "" {
		return false
	}
	for i := 0; i < len(token); i++ {
		if !isASCIIAlpha(token[i]) {
			return false
		}
		if i > 0 && isASCIIUpper(token[i]) {
			return false
		}
	}
	return true
}

func typedAssignEq(line string, at, op int) (int, bool) {
	if op != 1 || line[at] != ':' {
		return 0, false
	}
	rest := line[at+1:]
	ty := strings.TrimLeftFunc(rest, unicode.IsSpace)
	typeLen := strings.IndexFunc(ty, func(c rune) bool {
		return !isRuneASCIIAlnum(c) &&
			c != '_' && c != '.' && c != '[' && c != ']' && c != '|' && c != ' ' && c != ','
	})
	if typeLen <= 0 {
		return 0, false
	}
	after := ty[typeLen:]
	if strings.HasPrefix(after, "=") && !strings.HasPrefix(after, "==") {
		return len(line) - len(after), true
	}
	return 0, false
}

func valueAfter(line string, at int, shell bool, name []string, bare bareKind, header bool) bool {
	if at > len(line) {
		at = len(line)
	}
	rest := strings.TrimLeftFunc(line[at:], unicode.IsSpace)
	if afterParen, ok := strings.CutPrefix(rest, "("); ok {
		inner := strings.TrimLeftFunc(afterParen, unicode.IsSpace)
		if len(inner) > 0 && (inner[0] == '"' || inner[0] == '\'') {
			rest = inner
		}
	}
	strPrefixes := [6]string{"br", "rb", "b", "r", "u", "f"}
	for _, p := range strPrefixes {
		if r, ok := strings.CutPrefix(rest, p); ok && len(r) > 0 && (r[0] == '"' || r[0] == '\'') {
			rest = r
			break
		}
	}
	if header {
		end := strings.IndexAny(rest, "\"'")
		if end < 0 {
			end = len(rest)
		}
		return literalValue(rest[:end], '"', true, shell, name)
	}
	if len(rest) > 0 && (rest[0] == '"' || rest[0] == '\'' || rest[0] == '`') {
		q := rest[0]
		inner := rest[1:]
		end := strings.IndexByte(inner, q)
		if end < 0 {
			end = len(inner)
		}
		afterStart := min(end+1, len(inner))
		after := strings.TrimLeftFunc(inner[afterStart:], unicode.IsSpace)
		builds := strings.HasPrefix(after, ".join(") ||
			strings.HasPrefix(after, ".format(") ||
			strings.HasPrefix(after, ".split(") ||
			strings.HasPrefix(after, ".replace(")
		if (len(after) > 0 && (after[0] == '+' || after[0] == '%' || after[0] == '[' || after[0] == '*')) || builds {
			return false
		}
		return literalValue(inner[:end], q, true, shell, name)
	}
	fallbacks := [8]string{
		"os.getenv(",
		"getenv(",
		"os.environ",
		"environ.get(",
		"process.env",
		"ENV[",
		"ENV.fetch(",
		"System.getenv(",
	}
	isFallback := false
	for _, m := range fallbacks {
		if strings.HasPrefix(rest, m) {
			isFallback = true
			break
		}
	}
	if isFallback {
		end := strings.IndexAny(rest, ";#")
		if end < 0 {
			end = len(rest)
		}
		lits := quotedLiterals(rest[:end])
		if len(lits) == 0 {
			return false
		}
		last := lits[len(lits)-1]
		return literalValue(last.value, last.quote, true, shell, name)
	}
	if bare != bareNone && len(rest) > 0 {
		end := strings.IndexFunc(rest, func(c rune) bool {
			return unicode.IsSpace(c) || c == ',' || c == ')' || c == ';' || c == '}'
		})
		if end < 0 {
			end = len(rest)
		}
		token := rest[:end]
		if bare == bareYAML && yamlProse(token, rest[end:]) {
			return false
		}
		return literalValue(token, 0, false, shell, name)
	}
	return false
}

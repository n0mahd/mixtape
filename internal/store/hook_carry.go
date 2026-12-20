//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// MaxCarryScriptBytes is the largest script Mixtape copies into a hook's folder.
const MaxCarryScriptBytes = 256 * 1024

// HookCarry describes what a hook folder gets when carrying its script into Mixtape.
type HookCarry struct {
	Command     string
	File        *TreeFile
	MachineOnly *string
	Also        []string
	Script      *string
}

// CarryHook inspects command and, when it invokes a copyable script inside home,
// copies it and rewrites command to point at the bundled copy.
func CarryHook(home, command string) HookCarry {
	read := catalog.ReadHookCommand(command)
	var firstScript *string
	if scripts := read.ScriptsOutside(); len(scripts) > 0 {
		s := scripts[0].Path.Shown()
		firstScript = &s
	}
	out := HookCarry{
		Command: command,
		Also:    slices.Clone(read.Also),
		Script:  firstScript,
	}
	if read.Unclear != nil {
		msg := fmt.Sprintf("its command can't be read for sure: %s", *read.Unclear)
		out.MachineOnly = &msg
		return out
	}
	if sc, ok := read.SingleScript(); ok {
		if _, isOwn := sc.Path.(catalog.PathAtOwn); !isOwn {
			file, err := ReadHookScript(home, sc.Path)
			if err != nil {
				msg := err.Error()
				out.MachineOnly = &msg
				return out
			}
			rewritten, okR := read.Rewrite(command, file.Rel)
			if !okR {
				msg := "its command can't be rewritten"
				out.MachineOnly = &msg
				return out
			}
			out.Command = rewritten
			out.File = &file
		}
	}
	if len(read.Also) > 0 {
		msg := "it also names " + strings.Join(read.Also, ", ")
		out.MachineOnly = &msg
	}
	return out
}

func resolvePathAt(home string, p catalog.PathAt) (string, bool) {
	switch v := p.(type) {
	case catalog.PathAtHome:
		return filepath.Join(home, filepath.FromSlash(v.Rest)), true
	case catalog.PathAtAbsolute:
		return v.Path, true
	case catalog.PathAtOwn:
		return "", false
	}
	return "", false
}

// ReadHookScript reads a hook script for bundling into a hook folder: must be a
// regular non-symlink file inside home, outside key places, <= 256 KB, UTF-8 text
// without NUL or secrets, and not importing sibling files or folders.
func ReadHookScript(home string, p catalog.PathAt) (TreeFile, error) {
	shown := p.Shown()
	at, ok := resolvePathAt(home, p)
	if !ok {
		return TreeFile{}, fmt.Errorf("%s is already in its folder", shown)
	}
	if isKeyPlace(at) {
		return TreeFile{}, fmt.Errorf("%s is in a place for keys and passwords", shown)
	}
	info, err := os.Lstat(at)
	if err != nil {
		return TreeFile{}, fmt.Errorf("%s is not on this machine", shown)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return TreeFile{}, fmt.Errorf("%s is a link", shown)
	}
	if info.IsDir() {
		return TreeFile{}, fmt.Errorf("%s is a folder", shown)
	}
	if !info.Mode().IsRegular() {
		return TreeFile{}, fmt.Errorf("%s isn't a plain file", shown)
	}
	realHome, hErr := filepath.EvalSymlinks(home)
	if hErr != nil {
		realHome = home
	}
	realPath, rErr := filepath.EvalSymlinks(at)
	if rErr != nil {
		return TreeFile{}, fmt.Errorf("%s is not on this machine", shown)
	}
	relToHome, relErr := filepath.Rel(realHome, realPath)
	if relErr != nil || relToHome == ".." || strings.HasPrefix(relToHome, "../") {
		return TreeFile{}, fmt.Errorf("%s is outside your home folder", shown)
	}
	if isKeyPlace(realPath) {
		return TreeFile{}, fmt.Errorf("%s is in a place for keys and passwords", shown)
	}
	if info.Size() > MaxCarryScriptBytes {
		return TreeFile{}, fmt.Errorf("%s is larger than 256 KB", shown)
	}
	data, readErr := safefs.ReadBoundedRegular(realPath, MaxCarryScriptBytes)
	if readErr != nil {
		if errors.Is(readErr, safefs.ErrTooLarge) {
			return TreeFile{}, fmt.Errorf("%s is larger than 256 KB", shown)
		}
		return TreeFile{}, fmt.Errorf("%s can't be read", shown)
	}
	if !utf8.Valid(data) {
		return TreeFile{}, fmt.Errorf("%s isn't text", shown)
	}
	text := string(data)
	if strings.ContainsRune(text, 0) {
		return TreeFile{}, fmt.Errorf("%s isn't text", shown)
	}
	if line, hasSec := secret.FirstLine(text); hasSec {
		return TreeFile{}, fmt.Errorf("%s line %d looks like a secret; secrets never go in git", shown, line)
	}
	if beside, hasSib := siblingUsed(realPath, text); hasSib {
		return TreeFile{}, fmt.Errorf("%s uses %s beside it, which isn't carried", shown, beside)
	}
	base := filepath.Base(realPath)
	if base == "" || base == "." || base == "/" {
		base = "script"
	}
	return TreeFile{
		Rel:        CopyScriptName(base),
		Bytes:      data,
		Executable: info.Mode().Perm()&0o111 != 0,
	}, nil
}

func isKeyPlace(p string) bool {
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i, seg := range parts {
		switch seg {
		case ".ssh", ".gnupg", ".aws", ".kube", ".docker":
			return true
		case ".config":
			if i+1 < len(parts) && parts[i+1] == "gh" {
				return true
			}
		}
	}
	name := strings.ToLower(filepath.Base(p))
	if strings.HasPrefix(name, ".env") {
		return true
	}
	switch name {
	case ".netrc", ".git-credentials", ".pgpass":
		return true
	}
	for _, k := range [...]string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(name, k) {
			return true
		}
	}
	ext := strings.TrimPrefix(filepath.Ext(name), ".")
	return ext == "pem" || ext == "key"
}

var codeExts = []string{
	"py", "sh", "bash", "zsh", "js", "mjs", "cjs", "ts", "mts", "rb", "pl", "pm", "lua", "php",
}

func worthCheckingSibling(name string) bool {
	upper := strings.ToUpper(name)
	for _, g := range [...]string{"README", "LICENSE", "LICENCE", "CHANGELOG", "NOTICE", "COPYING"} {
		if upper == g || upper == g+".MD" || upper == g+".TXT" || upper == g+".RST" {
			return false
		}
	}
	if strings.HasSuffix(name, "~") || strings.Contains(name, ".bak-") || strings.Contains(name, ".orig-") {
		return false
	}
	for _, e := range [...]string{".bak", ".pyc", ".log", ".orig", ".swp", ".tmp"} {
		if strings.HasSuffix(name, e) {
			return false
		}
	}
	return true
}

func siblingUsed(scriptPath, text string) (string, bool) {
	dir := filepath.Dir(scriptPath)
	own := filepath.Base(scriptPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	limit := min(len(entries), 1000)
	var fileNames []string
	var folderNames []string
	for _, e := range entries[:limit] {
		name := e.Name()
		if name == own {
			continue
		}
		typ := e.Type()
		if typ.IsRegular() || typ&os.ModeSymlink != 0 {
			if worthCheckingSibling(name) {
				fileNames = append(fileNames, name)
			}
		} else if typ.IsDir() {
			if !strings.HasPrefix(name, ".") && name != "__pycache__" && name != "node_modules" {
				folderNames = append(folderNames, name)
			}
		}
	}
	slices.Sort(fileNames)
	for _, name := range fileNames {
		if namesSibling(text, name) {
			return name, true
		}
	}
	slices.Sort(folderNames)
	for _, f := range folderNames {
		if namesFolder(text, f) {
			return f + "/", true
		}
	}
	return "", false
}

func isIdentChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

func namesFolder(text, name string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		t := strings.TrimLeft(line, " \t")
		importing := strings.HasPrefix(t, "import ") ||
			strings.HasPrefix(t, "from ") ||
			strings.Contains(t, "require(") ||
			strings.Contains(t, "import(")
		offset := 0
		for {
			idx := strings.Index(line[offset:], name)
			if idx < 0 {
				break
			}
			i := offset + idx
			offset = i + len(name)
			var before rune
			hasBefore := false
			if i > 0 {
				before, _ = utf8.DecodeLastRuneInString(line[:i])
				hasBefore = true
			}
			after := line[i+len(name):]
			var afterRune rune
			hasAfter := false
			if after != "" {
				afterRune, _ = utf8.DecodeRuneInString(after)
				hasAfter = true
			}
			if (hasBefore && isIdentChar(before)) || (hasAfter && isIdentChar(afterRune)) {
				continue
			}
			trimmedAfter := strings.TrimSpace(strings.TrimLeft(after, `"'`))
			pathPart := strings.HasPrefix(trimmedAfter, "/")
			rooted := true
			if hasBefore && before == '/' {
				pre := line[:i-1]
				segStart := strings.LastIndexAny(pre, `/ "'(`) + 1
				seg := pre[segStart:]
				rooted = strings.HasSuffix(seg, ")") || strings.HasSuffix(seg, "}") || seg == "." || strings.HasPrefix(seg, "$")
			}
			if (pathPart && rooted) || (importing && (strings.HasPrefix(after, ".") || !hasAfter || !isIdentChar(afterRune))) {
				return true
			}
		}
	}
	return false
}

func namesSibling(text, name string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.ContainsRune(name, '.') {
			if wholeWord(line, name) {
				return true
			}
			continue
		}
		if len(name) >= 3 && lineHasFileMarker(line) && wholeWord(line, name) {
			return true
		}
	}
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 {
		return false
	}
	stem := name[:dot]
	ext := strings.ToLower(name[dot+1:])
	if len(stem) < 3 || !slices.Contains(codeExts, ext) {
		return false
	}
	for line := range strings.SplitSeq(text, "\n") {
		t := strings.TrimLeft(line, " \t")
		importing := strings.HasPrefix(t, "import ") ||
			strings.HasPrefix(t, "from ") ||
			strings.Contains(t, "require(") ||
			strings.Contains(t, "require_relative") ||
			strings.Contains(t, "import_module(") ||
			strings.Contains(t, "__import__(") ||
			strings.Contains(t, "import(") ||
			strings.HasPrefix(t, "use ") ||
			strings.HasPrefix(t, "source ") ||
			strings.HasPrefix(t, ". ")
		if importing && wholeWord(t, stem) {
			return true
		}
	}
	return false
}

func lineHasFileMarker(line string) bool {
	for _, m := range [...]string{"/", "open(", "join(", "Path(", "source ", ". ", "exec ", "read_text", "load("} {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}

func wholeWord(text, word string) bool {
	offset := 0
	for {
		idx := strings.Index(text[offset:], word)
		if idx < 0 {
			return false
		}
		i := offset + idx
		offset = i + len(word)
		if i > 0 {
			before, _ := utf8.DecodeLastRuneInString(text[:i])
			if isIdentChar(before) {
				continue
			}
		}
		after := text[i+len(word):]
		if after != "" {
			ar, size := utf8.DecodeRuneInString(after)
			if isIdentChar(ar) {
				continue
			}
			if ar == '.' && len(after) > size {
				nextR, _ := utf8.DecodeRuneInString(after[size:])
				if unicode.IsLetter(nextR) || unicode.IsDigit(nextR) {
					continue
				}
			}
		}
		return true
	}
}

// CopyScriptName sanitizes base into a safe filename inside a hook folder that
// never clashes with run.sh or hook.toml.
func CopyScriptName(base string) string {
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := strings.TrimLeft(b.String(), ".-")
	if len(name) > 80 {
		name = name[:80]
	}
	if name == "" {
		name = "script"
	}
	if strings.EqualFold(name, "run.sh") || strings.EqualFold(name, "hook.toml") {
		name = "wrapped-" + name
	}
	return name
}

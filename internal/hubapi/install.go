package hubapi

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// PairingTTL is how long a generated pairing code remains valid.
	PairingTTL = 15 * time.Minute
	// NoBuildsMessage is returned when `<stateDir>/dist/` holds no mxtp builds yet.
	NoBuildsMessage = `No mxtp builds on this hub yet. See "Providing mxtp builds to hand out" in the hub guide (https://docs.mxtp.dev/install-hub/#providing-mxtp-builds-to-hand-out).`
)

// InstallCommand returns the one-line POSIX install command for pairing a machine.
func InstallCommand(origin, code string) string {
	return fmt.Sprintf("curl -fsSL %s/install | sh -s -- %s", origin, code)
}

type cachedBuildDigest struct {
	mtime  time.Time
	size   int64
	sha256 string
}

var (
	installDigestMu    sync.Mutex
	installDigestCache = map[string]cachedBuildDigest{}
)

func cachedSHA256(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	mt := info.ModTime()
	sz := info.Size()

	installDigestMu.Lock()
	if hit, ok := installDigestCache[path]; ok && hit.mtime.Equal(mt) && hit.size == sz {
		installDigestMu.Unlock()
		return hit.sha256, true
	}
	installDigestMu.Unlock()

	sum, err := sha256FileHex(path)
	if err != nil {
		return "", false
	}
	installDigestMu.Lock()
	if len(installDigestCache) >= 64 {
		installDigestCache = map[string]cachedBuildDigest{}
	}
	installDigestCache[path] = cachedBuildDigest{mtime: mt, size: sz, sha256: sum}
	installDigestMu.Unlock()
	return sum, true
}

func isAllowedInstallBinary(name string) bool {
	for _, target := range ClientTargets {
		if name == "mxtp-"+target {
			return true
		}
	}
	return false
}

// HandleInstallScript serves `GET /install` and `GET /install.sh` with the
// hub's origin and SHA-256 digests of builds present in `<stateDir>/dist/`.
func (s *State) HandleInstallScript(w http.ResponseWriter, _ *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	distDir := filepath.Join(s.Writer.StateDir, "dist")
	var sums strings.Builder
	for _, target := range ClientTargets {
		p, ok := DistBuildPath(distDir, target)
		if !ok {
			continue
		}
		if sum, hok := cachedSHA256(p); hok {
			fmt.Fprintf(&sums, "  %s) sum=%s ;;\n", target, sum)
		}
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	if sums.Len() == 0 {
		escaped := strings.ReplaceAll(NoBuildsMessage, "'", `'\''`)
		body := fmt.Sprintf("#!/bin/sh\necho '%s' >&2\necho 'Nothing was installed or paired.' >&2\nexit 1\n", escaped)
		w.WriteHeader(http.StatusOK)
		_, wErr := io.WriteString(w, body)
		ignoreErr(wErr)
		return
	}
	origin := s.Writer.Origin
	body := installScriptText(origin, sums.String())
	w.WriteHeader(http.StatusOK)
	_, wErr := io.WriteString(w, body)
	ignoreErr(wErr)
}

// HandleInstallBinary serves `GET /install/{name}` and `GET /api/builds/{name}`
// for strictly allowlisted `mxtp-<os>-<arch>` binaries in `<stateDir>/dist/`.
func (s *State) HandleInstallBinary(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	name := r.PathValue("name")
	if !isAllowedInstallBinary(name) {
		writePlain(w, http.StatusNotFound, "No such mxtp build.\n")
		return
	}
	distRoot, err := os.OpenRoot(filepath.Join(s.Writer.StateDir, "dist"))
	if err != nil {
		writePlain(w, http.StatusNotFound, "This hub doesn't have that mxtp build.\n")
		return
	}
	defer func() { ignoreErr(distRoot.Close()) }()
	linfo, err := distRoot.Lstat(name)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		writePlain(w, http.StatusNotFound, "This hub doesn't have that mxtp build.\n")
		return
	}
	f, err := distRoot.Open(name)
	if err != nil {
		writePlain(w, http.StatusNotFound, "This hub doesn't have that mxtp build.\n")
		return
	}
	defer func() { ignoreErr(f.Close()) }()
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.WriteHeader(http.StatusOK)
	_, cErr := io.Copy(w, f)
	ignoreErr(cErr)
}

// HandleAPIBuilds serves `GET /api/builds` returning the SHA-256 digests of all
// client builds present in `<stateDir>/dist/` for authenticated machines or CLI.
func (s *State) HandleAPIBuilds(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	_, isClient := s.Writer.Clients.Authenticate(r.Header)
	_, isCLI := s.Writer.Tokens.Check(r.Header)
	if !isClient && !isCLI {
		writeJSONError(w, http.StatusUnauthorized, "Send a valid machine or CLI Bearer token.")
		return
	}
	distDir := filepath.Join(s.Writer.StateDir, "dist")
	builds := ClientBuilds(distDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"builds": builds,
	})
}

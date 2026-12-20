package hubapi

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"sync"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// MaxConcurrentPacks bounds concurrent tree-pack streams served by the hub.
	MaxConcurrentPacks = 4

	keepPackBytes = 16 << 20
	keptBytesCap  = 16 << 20
	keptPacksCap  = 16
)

type packKey struct {
	source string
	tree   string
	have   string
}

type packKind int

const (
	packBytes packKind = iota + 1
	packUnsafe
	packLarge
)

type packedResult struct {
	kind   packKind
	bytes  []byte
	reason string
}

type packSlot struct {
	once sync.Once
	res  *packedResult
	err  error
}

type cacheEntry struct {
	key  packKey
	slot *packSlot
}

// PackCache caches verified git tree packs (up to 16 entries / 16 MiB) so
// machines fetching the same update share one pack without repeated git forks.
type PackCache struct {
	mu    sync.Mutex
	slots []cacheEntry
}

// NewPackCache constructs an empty PackCache.
func NewPackCache() *PackCache {
	return &PackCache{}
}

func (pc *PackCache) slot(key packKey) *packSlot {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	for i, e := range pc.slots {
		if e.key == key {
			pc.slots = append(pc.slots[:i], pc.slots[i+1:]...)
			pc.slots = append(pc.slots, e)
			return e.slot
		}
	}
	sl := &packSlot{}
	pc.slots = append(pc.slots, cacheEntry{key: key, slot: sl})
	return sl
}

func (pc *PackCache) trim() {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	total := 0
	for _, e := range pc.slots {
		if e.slot.res != nil && e.slot.res.kind == packBytes {
			total += len(e.slot.res.bytes)
		}
	}
	for (len(pc.slots) > keptPacksCap || total > keptBytesCap) && len(pc.slots) > 0 {
		first := pc.slots[0]
		pc.slots = pc.slots[1:]
		if first.slot.res != nil && first.slot.res.kind == packBytes {
			total -= len(first.slot.res.bytes)
		}
	}
}

func decodeReleaseManifestB64(b64 string) ([]byte, bool) {
	if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
		return raw, true
	}
	if raw, err := base64.RawURLEncoding.DecodeString(b64); err == nil {
		return raw, true
	}
	return nil, false
}

func lookupPinned(
	store *ReleaseStore,
	keys []mcrypto.OwnerKey,
	origin string,
	rpID string,
	id mcrypto.SourceID,
	needle string,
	extract func(mcrypto.Source) (string, bool),
) (string, bool) {
	if err := git.CheckOID(needle); err != nil || len(keys) == 0 {
		return "", false
	}
	needleBytes := []byte(needle)
	nums := store.Numbers()
	var firstOwner *uint64
	for _, n := range nums {
		if rel, ok := store.Get(n); ok && rel.Signature != nil {
			v := n
			firstOwner = &v
			break
		}
	}
	for i := len(nums) - 1; i >= 0; i-- {
		n := nums[i]
		rel, ok := store.Get(n)
		if !ok {
			continue
		}
		raw, dok := decodeReleaseManifestB64(rel.Manifest)
		if !dok || !bytes.Contains(raw, needleBytes) {
			continue
		}
		var (
			verified *mcrypto.VerifiedRelease
			verr     error
		)
		if rel.Delegated != nil {
			var prior *uint64
			if firstOwner != nil && *firstOwner < n {
				prior = firstOwner
			}
			verified, verr = signer.VerifyStoredRelease(*rel, origin, keys, prior)
		} else {
			verified, verr = signer.VerifyRelease(*rel, keys, origin, rpID)
		}
		if verr != nil || verified == nil {
			continue
		}
		manifest := verified.Manifest()
		if manifest.Hub != origin {
			continue
		}
		for _, src := range manifest.Sources {
			if src.ID == id {
				if val, found := extract(src); found {
					return val, true
				}
			}
		}
	}
	return "", false
}

// PinnedTree returns the tree OID pinned by a stored verified release for id at commit.
func PinnedTree(store *ReleaseStore, keys []mcrypto.OwnerKey, origin, rpID string, id mcrypto.SourceID, commit string) (string, bool) {
	return lookupPinned(store, keys, origin, rpID, id, commit, func(src mcrypto.Source) (string, bool) {
		if src.Commit == commit {
			return src.Tree, true
		}
		return "", false
	})
}

// TreeIsPinned reports whether any stored verified release pins tree for id.
func TreeIsPinned(store *ReleaseStore, keys []mcrypto.OwnerKey, origin, rpID string, id mcrypto.SourceID, tree string) bool {
	_, ok := lookupPinned(store, keys, origin, rpID, id, tree, func(src mcrypto.Source) (string, bool) {
		if src.Tree == tree {
			return src.Tree, true
		}
		return "", false
	})
	return ok
}

var (
	errPackBusy    = errors.New("hub busy")
	errPackMissing = errors.New("tree missing")
)

func packOneTree(repo *git.Repo, tree, have string, limits git.TreeLimits) (*packedResult, error) {
	if err := repo.ValidateTree(tree, limits); err != nil {
		if errors.Is(err, git.ErrWrongTree) {
			return nil, errPackMissing
		}
		var unsafeErr *git.UnsafeTreeError
		if errors.As(err, &unsafeErr) {
			return &packedResult{kind: packUnsafe, reason: err.Error()}, nil
		}
		return nil, err
	}
	readPack := func(base string) ([]byte, bool, error) {
		tp, err := repo.PackTreeSince(tree, base, git.MaxPackBytes)
		if err != nil {
			return nil, false, err
		}
		defer func() { ignoreErr(tp.Close()) }()
		lr := io.LimitReader(tp, keepPackBytes+1)
		data, rerr := io.ReadAll(lr)
		if rerr != nil {
			return nil, false, rerr
		}
		if len(data) > keepPackBytes {
			return nil, true, nil
		}
		return data, false, nil
	}
	data, large, err := readPack(have)
	if err != nil && have != "" {
		data, large, err = readPack("")
	}
	if err != nil {
		return nil, err
	}
	if large {
		return &packedResult{kind: packLarge}, nil
	}
	return &packedResult{kind: packBytes, bytes: data}, nil
}

// HandleAPISource serves `GET /api/source/{key}/{commit}[?have=<tree>]`.
func (s *State) HandleAPISource(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	commit := r.PathValue("commit")
	have := r.URL.Query().Get("have")
	s.serveTreePack(w, r, key, commit, have)
}

// HandleAPIPack serves `GET /api/pack?source=<key>&commit=<oid>[&have=<tree>]`.
func (s *State) HandleAPIPack(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("source")
	if key == "" {
		key = q.Get("key")
	}
	commit := q.Get("commit")
	have := q.Get("have")
	s.serveTreePack(w, r, key, commit, have)
}

func (s *State) serveTreePack(w http.ResponseWriter, r *http.Request, key, commit, have string) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if _, ok := s.Writer.Clients.Authenticate(r.Header); !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	if err := git.CheckOID(commit); err != nil {
		writePlain(w, http.StatusNotFound, "That isn't a full commit id.\n")
		return
	}
	id, ok := SourceIDFromKey(key)
	if !ok {
		writePlain(w, http.StatusNotFound, "This hub has no such source.\n")
		return
	}
	var root string
	switch id.Kind {
	case "knowledge":
		root = s.Sources.Knowledge
	case "public-skills":
		root = s.Sources.PublicSkills
	default:
		root = ""
	}
	if root == "" {
		writePlain(w, http.StatusNotFound, "This hub has no such source.\n")
		return
	}
	ownerKeys := s.Writer.Signer.OwnerKeys()
	rpID := s.Writer.RPID()
	tree, pinned := PinnedTree(s.Writer.Releases, ownerKeys, s.Writer.Origin, rpID, id, commit)
	if !pinned {
		writePlain(w, http.StatusNotFound, "No update pins that commit for this source, or the hub no longer has it.\n")
		return
	}
	if have != "" {
		if have == tree || git.CheckOID(have) != nil || !TreeIsPinned(s.Writer.Releases, ownerKeys, s.Writer.Origin, rpID, id, have) {
			have = ""
		}
	}

	ck := packKey{source: key, tree: tree, have: have}
	sl := s.Writer.Packs.slot(ck)
	sl.once.Do(func() {
		select {
		case s.TreePacks <- struct{}{}:
			defer func() { <-s.TreePacks }()
		default:
			sl.err = errPackBusy
			return
		}
		repo, err := s.Writer.Repo(root)
		if err != nil {
			sl.err = errPackMissing
			return
		}
		sl.res, sl.err = packOneTree(repo, tree, have, git.DefaultTreeLimits)
	})
	s.Writer.Packs.trim()

	if sl.err != nil {
		switch {
		case errors.Is(sl.err, errPackBusy):
			writePlain(w, http.StatusServiceUnavailable, "The hub is busy sending updates. Try again in a moment.\n")
		case errors.Is(sl.err, errPackMissing):
			writePlain(w, http.StatusNotFound, "No update pins that commit for this source, or the hub no longer has it.\n")
		default:
			writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		}
		return
	}
	if sl.res == nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}

	webauth.MarkNoCompress(w)
	switch sl.res.kind {
	case packUnsafe:
		writePlain(w, http.StatusUnprocessableEntity, "The pinned tree failed safety checks and cannot be served.\n")
	case packBytes:
		w.Header().Set("Content-Type", "application/x-git-packed-objects")
		w.WriteHeader(http.StatusOK)
		_, wErr := w.Write(sl.res.bytes)
		ignoreErr(wErr)
	case packLarge:
		select {
		case s.TreePacks <- struct{}{}:
			defer func() { <-s.TreePacks }()
		default:
			writePlain(w, http.StatusServiceUnavailable, "The hub is busy sending updates. Try again in a moment.\n")
			return
		}
		repo, err := s.Writer.Repo(root)
		if err != nil {
			writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
			return
		}
		tp, err := repo.PackTreeSince(tree, have, git.MaxPackBytes)
		if err != nil {
			writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
			return
		}
		defer func() { ignoreErr(tp.Close()) }()
		w.Header().Set("Content-Type", "application/x-git-packed-objects")
		w.WriteHeader(http.StatusOK)
		_, cErr := io.Copy(w, tp)
		ignoreErr(cErr)
	}
}

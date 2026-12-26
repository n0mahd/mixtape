package nativeui

import (
	"image"
	"sync"

	"gioui.org/op"
	"gioui.org/op/clip"
)

const maxCachedPaths = 128

const (
	shapeKindRRect uint8 = 0
	shapeKindIcon  uint8 = 1
)

type shapePathKey struct {
	kind           uint8
	w, h           int
	nw, ne, se, sw int
}

type cachedPathEntry struct {
	ops  op.Ops
	spec clip.PathSpec
}

var shapePathCache = struct {
	mu      sync.Mutex
	entries map[shapePathKey]*cachedPathEntry
	order   []shapePathKey
}{
	entries: make(map[shapePathKey]*cachedPathEntry, maxCachedPaths),
	order:   make([]shapePathKey, 0, maxCachedPaths),
}

func clampCornerRadius(r, w, h int) int {
	if r <= 0 {
		return 0
	}
	limit := min(w/2, h/2)
	if r > limit {
		return limit
	}
	return r
}

// cachedRRectPath returns a persistent op.Ops-backed clip.PathSpec for a rounded
// rectangle at (0, 0, w, h) so Gio's GPU pathCache hits across frames instead of
// reallocating VBOs every frame.
func cachedRRectPath(w, h, nw, ne, se, sw int) clip.PathSpec {
	key := shapePathKey{
		kind: shapeKindRRect,
		w:    w,
		h:    h,
		nw:   clampCornerRadius(nw, w, h),
		ne:   clampCornerRadius(ne, w, h),
		se:   clampCornerRadius(se, w, h),
		sw:   clampCornerRadius(sw, w, h),
	}
	return lookupOrBuildShapePath(key, func(ops *op.Ops) clip.PathSpec {
		rr := clip.RRect{
			Rect: image.Rect(0, 0, key.w, key.h),
			NW:   key.nw,
			NE:   key.ne,
			SE:   key.se,
			SW:   key.sw,
		}
		return rr.Path(ops)
	})
}

// cachedIconPath returns a persistent op.Ops-backed clip.PathSpec for a vector icon
// at pixel size px.
func cachedIconPath(kind IconKind, px int, build func(*op.Ops) clip.PathSpec) clip.PathSpec {
	key := shapePathKey{
		kind: shapeKindIcon,
		w:    int(kind),
		h:    px,
	}
	return lookupOrBuildShapePath(key, build)
}

func lookupOrBuildShapePath(key shapePathKey, build func(*op.Ops) clip.PathSpec) clip.PathSpec {
	shapePathCache.mu.Lock()
	defer shapePathCache.mu.Unlock()

	if existing, ok := shapePathCache.entries[key]; ok {
		return existing.spec
	}

	if len(shapePathCache.entries) >= maxCachedPaths && len(shapePathCache.order) > 0 {
		oldest := shapePathCache.order[0]
		copy(shapePathCache.order, shapePathCache.order[1:])
		shapePathCache.order = shapePathCache.order[:len(shapePathCache.order)-1]
		delete(shapePathCache.entries, oldest)
	}

	entry := &cachedPathEntry{}
	entry.spec = build(&entry.ops)
	shapePathCache.entries[key] = entry
	shapePathCache.order = append(shapePathCache.order, key)
	return entry.spec
}

func cachedShapePathCount() int {
	shapePathCache.mu.Lock()
	defer shapePathCache.mu.Unlock()
	return len(shapePathCache.entries)
}

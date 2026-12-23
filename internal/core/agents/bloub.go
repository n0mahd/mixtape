// Copyright (c) 2026 Jérémy Perret — silhouette, expression, and palette
// derivation logic adapted from @norbert_bodziony/bloub (MIT License).

package agents

import (
	"strconv"
	"strings"
	"unicode/utf16"
)

// BloubAvatarSpec identifies a validated OpenBot Bloub avatar variant.
type BloubAvatarSpec struct {
	Shape      string
	Expression string
	Style      string
}

var seededAvatarSilhouettes = [...]string{
	"cercle",
	"galet",
	"squircle",
	"capsule",
	"triangle",
	"hexagone",
	"nuage",
	"goutte",
	"carre",
	"losange",
	"pentagone",
}

var seededSupportedSilhouettes = [...]string{
	"cercle",
	"galet",
	"squircle",
	"capsule",
	"triangle",
	"hexagone",
	"nuage",
	"carre",
	"losange",
	"pentagone",
}

var bloubExpressions = [...]string{
	"neutre",
	"attentif",
	"surpris",
	"excite",
	"heureux",
	"hilare",
	"colere",
	"triste",
	"effraye",
	"mefiant",
	"confus",
	"curieux",
	"fier",
	"timide",
	"blase",
	"somnolent",
}

var bloubHueColors = map[int]string{
	0:   "#e8483f",
	30:  "#f08a24",
	55:  "#f0b429",
	100: "#8ece34",
	150: "#3ecf8e",
	185: "#2fbfa0",
	215: "#3b93f0",
	245: "#5d67ee",
	280: "#8b5cf6",
	320: "#e152b0",
}

var bloubAutomaticColors = [...]string{
	"#e8483f",
	"#f08a24",
	"#f0b429",
	"#3ecf8e",
	"#2fbfa0",
	"#3b93f0",
	"#8b5cf6",
	"#e152b0",
}

var bloubAllowedShapes = map[string]struct{}{
	"cercle":    {},
	"galet":     {},
	"squircle":  {},
	"capsule":   {},
	"triangle":  {},
	"hexagone":  {},
	"nuage":     {},
	"goutte":    {},
	"carre":     {},
	"losange":   {},
	"pentagone": {},
	"fantome":   {},
	"meduse":    {},
	"poulpe":    {},
}

var bloubAllowedExpressions = map[string]struct{}{
	"neutre":    {},
	"attentif":  {},
	"surpris":   {},
	"excite":    {},
	"heureux":   {},
	"hilare":    {},
	"colere":    {},
	"triste":    {},
	"effraye":   {},
	"mefiant":   {},
	"confus":    {},
	"curieux":   {},
	"fier":      {},
	"timide":    {},
	"blase":     {},
	"somnolent": {},
}

// fnv1a32UTF16 computes the 32-bit FNV-1a hash over UTF-16 code units, matching
// JavaScript String.prototype.charCodeAt hashing for both ASCII and Unicode seeds.
func fnv1a32UTF16(s string) uint32 {
	var h uint32 = 2166136261
	for _, u := range utf16.Encode([]rune(s)) {
		h ^= uint32(u)
		h *= 16777619
	}
	return h
}

func bloubStableIndex(seed string, length uint32) int {
	if length == 0 {
		return 0
	}
	return int(fnv1a32UTF16(seed) % length)
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseBloubSeedSuffix matches OpenBot's `:([a-z]+):(?:face|flat):\d+$` and
// `:flat:\d+$` suffixes without regular expressions.
func parseBloubSeedSuffix(seed string) (namedShape string, isFlat bool) {
	idx3 := strings.LastIndexByte(seed, ':')
	if idx3 < 0 || !isAllASCIIDigits(seed[idx3+1:]) {
		return "", false
	}
	beforeDigits := seed[:idx3]
	idx2 := strings.LastIndexByte(beforeDigits, ':')
	if idx2 < 0 {
		return "", false
	}
	mode := beforeDigits[idx2+1:]
	if mode != "face" && mode != "flat" {
		return "", false
	}
	isFlat = mode == "flat"

	beforeMode := beforeDigits[:idx2]
	idx1 := strings.LastIndexByte(beforeMode, ':')
	if idx1 < 0 {
		return "", isFlat
	}
	cand := beforeMode[idx1+1:]
	switch cand {
	case "fantome", "meduse", "poulpe":
		return cand, isFlat
	default:
		return "", isFlat
	}
}

// DeriveOpenBotBloubProfile deterministically derives the resolved hex color
// and compact non-reversible Bloub variant (`bloub-<shape>-<expression>-<style>`)
// from OpenBot's avatarSeed, avatarHue, and avatarColor metadata without ever
// persisting the raw seed or UUID.
func DeriveOpenBotBloubProfile(seed, hue, explicitColor string) (resolvedColor, variant string) {
	cleanSeed := strings.TrimSpace(seed)
	namedShape, isFlat := parseBloubSeedSuffix(cleanSeed)

	shape := namedShape
	if shape == "" {
		shape = seededAvatarSilhouettes[bloubStableIndex(cleanSeed+":shape", uint32(len(seededAvatarSilhouettes)))]
		if shape == "goutte" {
			shape = seededSupportedSilhouettes[bloubStableIndex(cleanSeed+":shape:replacement", uint32(len(seededSupportedSilhouettes)))]
		}
	}

	expression := bloubExpressions[bloubStableIndex(cleanSeed+":expression", uint32(len(bloubExpressions)))]

	style := "plush"
	if isFlat {
		style = "flat"
	}

	if norm, ok := NormalizeAvatarColor(explicitColor); ok {
		resolvedColor = norm
	} else if hueInt, err := strconv.Atoi(strings.TrimSpace(hue)); err == nil {
		if c, ok := bloubHueColors[hueInt]; ok {
			resolvedColor = c
		}
	}
	if resolvedColor == "" {
		resolvedColor = bloubAutomaticColors[bloubStableIndex(cleanSeed+":color", uint32(len(bloubAutomaticColors)))]
	}

	return resolvedColor, "bloub-" + shape + "-" + expression + "-" + style
}

// ParseBloubAvatarVariant validates and parses a `bloub-<shape>-<expression>-<style>`
// variant string against the strict closed allowlist of 14 shapes, 16 expressions,
// and 2 styles (`plush`, `flat`).
func ParseBloubAvatarVariant(variant string) (BloubAvatarSpec, bool) {
	rest, ok := strings.CutPrefix(variant, "bloub-")
	if !ok {
		return BloubAvatarSpec{}, false
	}
	shape, rem, ok := strings.Cut(rest, "-")
	if !ok {
		return BloubAvatarSpec{}, false
	}
	expression, style, ok := strings.Cut(rem, "-")
	if !ok || strings.ContainsRune(style, '-') {
		return BloubAvatarSpec{}, false
	}
	if _, ok := bloubAllowedShapes[shape]; !ok {
		return BloubAvatarSpec{}, false
	}
	if _, ok := bloubAllowedExpressions[expression]; !ok {
		return BloubAvatarSpec{}, false
	}
	if style != "plush" && style != "flat" {
		return BloubAvatarSpec{}, false
	}
	return BloubAvatarSpec{
		Shape:      shape,
		Expression: expression,
		Style:      style,
	}, true
}

// Package nativeui provides Mixtape's pure-Go Gio Tactile Studio widget kit.
package nativeui

import (
	"embed"
	"fmt"
	"sync"

	"gioui.org/font"
	"gioui.org/font/opentype"
	"gioui.org/text"
	tsfont "github.com/go-text/typesetting/font"
	tsot "github.com/go-text/typesetting/font/opentype"
)

// Exact Mixtape fonts decompressed from internal/webviews/static/fonts/*.woff2
// (SIL Open Font License 1.1; see internal/webviews/static/fonts/LICENSES.md).
//
//go:embed assets/fonts/inter.ttf assets/fonts/alfa-slab-one.ttf assets/fonts/ibm-plex-mono-400.ttf assets/fonts/ibm-plex-mono-500.ttf
var fontFS embed.FS

const (
	// FamilyUI is Mixtape's working UI typeface (Inter, variable wght 400–900).
	FamilyUI font.Typeface = "Inter"
	// FamilyDisplay is Mixtape's uppercase slab wordmark & masthead typeface.
	FamilyDisplay font.Typeface = "Alfa Slab One"
	// FamilyMono is Mixtape's monospace typeface for paths, counts, diffs, and code.
	FamilyMono font.Typeface = "IBM Plex Mono"
)

var (
	fontOnce       sync.Once
	fontCollection []font.FontFace
	fontErr        error
)

type varFace struct {
	font       *tsfont.Font
	variations []tsfont.Variation
}

func (v varFace) Face() *tsfont.Face {
	f := tsfont.NewFace(v.font)
	if len(v.variations) > 0 {
		f.SetVariations(v.variations)
	}
	return f
}

// FontCollection parses and caches all embedded Mixtape OpenType fonts.
func FontCollection() ([]font.FontFace, error) {
	fontOnce.Do(func() {
		var out []font.FontFace

		// inter.ttf is a variable font (wght 400..900). Parse it once into a shared
		// *tsfont.Font and wrap each weight in a varFace whose Face() applies the
		// exact OpenType `wght` variation axis on every constructed *tsfont.Face.
		interRaw, err := fontFS.ReadFile("assets/fonts/inter.ttf")
		if err != nil {
			fontErr = fmt.Errorf("read embedded font inter.ttf: %w", err)
			return
		}
		parsedInter, err := opentype.Parse(interRaw)
		if err != nil {
			fontErr = fmt.Errorf("parse embedded font inter.ttf: %w", err)
			return
		}
		interFont := parsedInter.Face().Font
		wghtTag := tsot.NewTag('w', 'g', 'h', 't')
		interWeights := []struct {
			weight font.Weight
			axis   float32
		}{
			{font.Normal, 400},
			{font.Medium, 500},
			{font.SemiBold, 600},
			{font.Bold, 700},
		}
		for _, iw := range interWeights {
			out = append(out, font.FontFace{
				Font: font.Font{
					Typeface: FamilyUI,
					Weight:   iw.weight,
					Style:    font.Regular,
				},
				Face: varFace{
					font:       interFont,
					variations: []tsfont.Variation{{Tag: wghtTag, Value: iw.axis}},
				},
			})
		}

		// Static faces: Alfa Slab One and IBM Plex Mono 400/500.
		type staticSpec struct {
			path     string
			typeface font.Typeface
			weights  []font.Weight
		}
		statics := []staticSpec{
			{
				path:     "assets/fonts/alfa-slab-one.ttf",
				typeface: FamilyDisplay,
				weights:  []font.Weight{font.Normal, font.Bold},
			},
			{
				path:     "assets/fonts/ibm-plex-mono-400.ttf",
				typeface: FamilyMono,
				weights:  []font.Weight{font.Normal},
			},
			{
				path:     "assets/fonts/ibm-plex-mono-500.ttf",
				typeface: FamilyMono,
				weights:  []font.Weight{font.Medium, font.SemiBold, font.Bold},
			},
		}
		for _, s := range statics {
			raw, err := fontFS.ReadFile(s.path)
			if err != nil {
				fontErr = fmt.Errorf("read embedded font %s: %w", s.path, err)
				return
			}
			faces, err := opentype.ParseCollection(raw)
			if err != nil {
				fontErr = fmt.Errorf("parse embedded font %s: %w", s.path, err)
				return
			}
			if len(faces) == 0 {
				fontErr = fmt.Errorf("embedded font %s contained no faces", s.path)
				return
			}
			baseFace := faces[0].Face
			for _, w := range s.weights {
				out = append(out, font.FontFace{
					Font: font.Font{
						Typeface: s.typeface,
						Weight:   w,
						Style:    font.Regular,
					},
					Face: baseFace,
				})
			}
		}
		fontCollection = out
	})
	if fontErr != nil {
		return nil, fontErr
	}
	return fontCollection, nil
}

// NewShaper constructs a Gio text.Shaper loaded strictly with Mixtape's embedded fonts.
func NewShaper() (*text.Shaper, error) {
	col, err := FontCollection()
	if err != nil {
		return nil, err
	}
	return text.NewShaper(text.NoSystemFonts(), text.WithCollection(col)), nil
}

// Font helpers for consistent typography across the kit.
func FontUI() font.Font         { return font.Font{Typeface: FamilyUI, Weight: font.Normal} }
func FontUIMedium() font.Font   { return font.Font{Typeface: FamilyUI, Weight: font.Medium} }
func FontUISemiBold() font.Font { return font.Font{Typeface: FamilyUI, Weight: font.SemiBold} }
func FontUIBold() font.Font     { return font.Font{Typeface: FamilyUI, Weight: font.Bold} }
func FontDisplay() font.Font    { return font.Font{Typeface: FamilyDisplay, Weight: font.Normal} }
func FontMono() font.Font       { return font.Font{Typeface: FamilyMono, Weight: font.Normal} }
func FontMonoMedium() font.Font { return font.Font{Typeface: FamilyMono, Weight: font.Medium} }

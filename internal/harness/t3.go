package harness

import (
	"errors"
	"fmt"
	"strings"
)

// T3 Code userdata paths and knowledge-repo paths.
const (
	T3ThemesDir            = ".t3/userdata/themes"
	T3KeybindingsFile      = ".t3/userdata/keybindings.json"
	T3StoreThemesDir       = "t3/themes"
	T3StoreKeybindingsFile = "t3/keybindings.json"
)

// T3ThemeColorKeys lists all 23 color tokens in T3 Code's theme colors schema.
var T3ThemeColorKeys = []string{
	"chrome",
	"toolbar",
	"toolbarForeground",
	"toolbarBorder",
	"text",
	"border",
	"focus",
	"sidebar",
	"sidebarForeground",
	"sidebarBorder",
	"sidebarRowHover",
	"sidebarRowActive",
	"sidebarRowSelected",
	"error",
	"warning",
	"codeBackground",
	"codeForeground",
	"terminalBackground",
	"terminalForeground",
	"terminalCursor",
	"terminalSelection",
	"terminalScrollbar",
	"terminalScrollbarHover",
}

// IsValidHexColor reports whether value is a CSS hex color (#RGB, #RGBA, #RRGGBB, or #RRGGBBAA).
func IsValidHexColor(value string) bool {
	hex, ok := strings.CutPrefix(value, "#")
	if !ok {
		return false
	}
	switch len(hex) {
	case 3, 4, 6, 8:
	default:
		return false
	}
	for i := 0; i < len(hex); i++ {
		if !isASCIIHexDigit(hex[i]) {
			return false
		}
	}
	return true
}

func validateColorsMap(colors *OrderedObject, prefix string) error {
	for _, m := range colors.Members {
		s, ok := m.Value.AsString()
		if !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("`%s.%s` must be a non-empty string", prefix, m.Key)
		}
	}
	return nil
}

// ValidateThemeJSON validates a T3 Code theme JSON file.
func ValidateThemeJSON(text string) error {
	val, err := ParseStrictJSON([]byte(text))
	if err != nil {
		var fe *FormatError
		if errors.As(err, &fe) {
			return fmt.Errorf("not valid JSON (line %d, column %d)", fe.Line, fe.Column)
		}
		return fmt.Errorf("not valid JSON: %w", err)
	}
	obj, ok := val.AsObject()
	if !ok {
		return errors.New("top-level JSON value must be an object")
	}
	nonEmptyStr := func(key string) (string, error) {
		s, okStr := obj.Get(key).AsString()
		if !okStr || strings.TrimSpace(s) == "" {
			return "", fmt.Errorf("missing or non-string `%s`", key)
		}
		return s, nil
	}
	if _, errName := nonEmptyStr("name"); errName != nil {
		return errName
	}
	appearance, errApp := nonEmptyStr("appearance")
	if errApp != nil {
		return errApp
	}
	if appearance != "light" && appearance != "dark" {
		return errors.New("`appearance` must be \"light\" or \"dark\"")
	}
	if _, errCanvas := nonEmptyStr("canvas"); errCanvas != nil {
		return errCanvas
	}
	if _, errAccent := nonEmptyStr("accent"); errAccent != nil {
		return errAccent
	}
	colors, ok := obj.Get("colors").AsObject()
	if !ok {
		return errors.New("missing or non-object `colors`")
	}
	if err := validateColorsMap(colors, "colors"); err != nil {
		return err
	}
	if css := obj.Get("css"); css != nil && css.Kind != JSONString {
		return errors.New("`css` must be a string")
	}
	if variantsVal := obj.Get("variants"); variantsVal != nil {
		variants, okVar := variantsVal.AsObject()
		if !okVar {
			return errors.New("`variants` must be an object")
		}
		for _, vm := range variants.Members {
			mode := vm.Key
			if mode != "light" && mode != "dark" {
				return fmt.Errorf("`variants.%s` key must be \"light\" or \"dark\"", mode)
			}
			variant, okV := vm.Value.AsObject()
			if !okV {
				return fmt.Errorf("`variants.%s` must be an object", mode)
			}
			for _, field := range []string{"canvas", "accent"} {
				if fv := variant.Get(field); fv != nil {
					s, okS := fv.AsString()
					if !okS || strings.TrimSpace(s) == "" {
						return fmt.Errorf("`variants.%s.%s` must be a non-empty string", mode, field)
					}
				}
			}
			if vColorsVal := variant.Get("colors"); vColorsVal != nil {
				vColors, okVC := vColorsVal.AsObject()
				if !okVC {
					return fmt.Errorf("`variants.%s.colors` must be an object", mode)
				}
				if err := validateColorsMap(vColors, fmt.Sprintf("variants.%s.colors", mode)); err != nil {
					return err
				}
			}
			if vCSS := variant.Get("css"); vCSS != nil && vCSS.Kind != JSONString {
				return fmt.Errorf("`variants.%s.css` must be a string", mode)
			}
		}
	}
	return nil
}

// ValidateKeybindingsJSON validates a T3 Code keybindings.json file (an array of objects).
func ValidateKeybindingsJSON(text string) error {
	val, err := ParseStrictJSON([]byte(text))
	if err != nil {
		var fe *FormatError
		if errors.As(err, &fe) {
			return fmt.Errorf("not valid JSON (line %d, column %d)", fe.Line, fe.Column)
		}
		return fmt.Errorf("not valid JSON: %w", err)
	}
	items, ok := val.AsArray()
	if !ok {
		return errors.New("top-level JSON value must be an array")
	}
	for i, item := range items {
		if item.Kind != JSONObject {
			return fmt.Errorf("entry %d must be a JSON object", i+1)
		}
	}
	return nil
}

package store

import (
	"testing"
)

func TestParseYAMLMappingExtendedBlockScalarsAndMultilinePlain(t *testing.T) {
	t.Parallel()

	src := `name: my-skill
description: First line of description
  second indented line
  third indented line
keep_literal: |+ # keep trailing blanks
  alpha
  beta

keep_folded: >+ # folded keep
  para one line one
  para one line two

  para two

explicit_indent: |2
    indented two spaces
  at base indent
comment_strip: |- # inline comment on header
  trimmed line
nested:
  summary: Nested plain
    continuation line
`
	m, err := parseYAMLMapping(src)
	if err != nil {
		t.Fatalf("parseYAMLMapping failed: %v", err)
	}
	if got := m.vals["description"].str; got != "First line of description second indented line third indented line" {
		t.Fatalf("description = %q", got)
	}
	if got := m.vals["keep_literal"].str; got != "alpha\nbeta\n\n" {
		t.Fatalf("keep_literal = %q, want %q", got, "alpha\nbeta\n\n")
	}
	if got := m.vals["keep_folded"].str; got != "para one line one para one line two\npara two\n\n" {
		t.Fatalf("keep_folded = %q, want %q", got, "para one line one para one line two\npara two\n\n")
	}
	if got := m.vals["explicit_indent"].str; got != "  indented two spaces\nat base indent\n" {
		t.Fatalf("explicit_indent = %q, want %q", got, "  indented two spaces\nat base indent\n")
	}
	if got := m.vals["comment_strip"].str; got != "trimmed line" {
		t.Fatalf("comment_strip = %q, want %q", got, "trimmed line")
	}
	nested := m.vals["nested"]
	if nested.kind != yamlMap || nested.vals["summary"].str != "Nested plain continuation line" {
		t.Fatalf("nested.summary = %+v", nested)
	}

	foldedEdgeCases := `leading_blank: >

  hello
  world
blank_before_indented: >
  para1

    indented
two_blanks_before_indented: >
  para1


    indented
blank_after_indented: >2
    indented

  para2
mixed: >
  a
  b

    c
    d

  e
`
	em, err := parseYAMLMapping(foldedEdgeCases)
	if err != nil {
		t.Fatalf("parseYAMLMapping(foldedEdgeCases) failed: %v", err)
	}
	for k, want := range map[string]string{
		"leading_blank":              "\nhello world\n",
		"blank_before_indented":      "para1\n\n  indented\n",
		"two_blanks_before_indented": "para1\n\n\n  indented\n",
		"blank_after_indented":       "  indented\n\npara2\n",
		"mixed":                      "a b\n\n  c\n  d\n\ne\n",
	} {
		if got := em.vals[k].str; got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
}

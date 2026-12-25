package catalog

import (
	"fmt"
	"strings"
)

// DefKind identifies stored Markdown definitions (currently slash commands).
type DefKind uint8

const (
	// DefCommand is a slash command stored under commands/<name>.md.
	DefCommand DefKind = iota + 1
)

// AllDefKinds returns all definition kinds in canonical order.
func AllDefKinds() [1]DefKind {
	return [1]DefKind{DefCommand}
}

// StoreDir returns the knowledge repo folder name ("commands").
func (k DefKind) StoreDir() string {
	switch k {
	case DefCommand:
		return "commands"
	}
	return ""
}

// Noun returns the human-readable noun ("command").
func (k DefKind) Noun() string {
	switch k {
	case DefCommand:
		return "command"
	}
	return ""
}

// ID returns the table/key identifier ("command").
func (k DefKind) ID() string {
	switch k {
	case DefCommand:
		return "command"
	}
	return ""
}

// Definition represents one slash command parsed from its Markdown store file.
type Definition struct {
	Keys   []string
	Fields map[string]string
	Tools  map[string][]string
	Body   string
}

// Field returns the non-empty frontmatter value for key, if present.
func (d Definition) Field(key string) (string, bool) {
	v, ok := d.Fields[key]
	if !ok || strings.TrimSpace(v) == "" {
		return "", false
	}
	return v, true
}

// Description returns the description frontmatter field, if non-empty.
func (d Definition) Description() (string, bool) {
	return d.Field("description")
}

// RunsByItself explains in plain words anything that lets this definition execute
// commands or tools autonomously on a machine.
func (d Definition) RunsByItself(kind DefKind) []string {
	var why []string
	switch kind {
	case DefCommand:
		var shell []string
		for line := range strings.SplitSeq(d.Body, "\n") {
			if strings.Contains(line, "!`") {
				shell = append(shell, strings.TrimSpace(line))
			}
		}
		if len(shell) == 1 {
			why = append(why, fmt.Sprintf("runs a shell command before the prompt: %s", shell[0]))
		} else if len(shell) > 1 {
			why = append(why, fmt.Sprintf("runs %d shell commands before the prompt, the first: %s", len(shell), shell[0]))
		}
		if tools := d.Tools["allowed-tools"]; len(tools) > 0 {
			why = append(why, fmt.Sprintf("may use %s without asking", strings.Join(tools, ", ")))
		}
	}
	return why
}

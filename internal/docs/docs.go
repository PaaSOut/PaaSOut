// Package docs holds PaaSOut's built-in documentation, readable offline with `paasout docs`
// and as MCP resources.
package docs

import (
	"embed"
	"sort"
	"strings"
)

//go:embed topics/*.md
var fs embed.FS

// Topics lists topic names.
func Topics() []string {
	entries, _ := fs.ReadDir("topics")
	var out []string
	for _, e := range entries {
		out = append(out, strings.TrimSuffix(e.Name(), ".md"))
	}
	sort.Strings(out)
	return out
}

// Get returns a topic's markdown.
func Get(topic string) (string, bool) {
	data, err := fs.ReadFile("topics/" + topic + ".md")
	return string(data), err == nil
}

// Title returns a topic's first heading.
func Title(topic string) string {
	s, _ := Get(topic)
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimPrefix(line, "# ")
}

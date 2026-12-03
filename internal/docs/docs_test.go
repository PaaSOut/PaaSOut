package docs

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The topics are shown by `paasout docs` and rendered on the website by a small Markdown
// converter, so they stick to a few constructs. These tests keep them to it.

// Every topic the website and the other topics link to.
var wantTopics = []string{
	"agents", "approvals", "backups", "cutover", "databases", "deploy-on-push", "getting-started",
	"gotchas", "install", "keep-and-skip", "remove", "runtimes", "secrets", "server-layout",
	"servers", "sources", "troubleshooting", "ui", "volumes", "writing-an-adapter",
}

func TestTopics(t *testing.T) {
	got := Topics()
	for _, w := range wantTopics {
		if !slices.Contains(got, w) {
			t.Errorf("topic %s is missing", w)
		}
	}
	for _, topic := range got {
		s, ok := Get(topic)
		if !ok || !strings.HasPrefix(s, "# ") {
			t.Errorf("%s: must start with a `# Title` line", topic)
		}
		if title := Title(topic); title == "" || strings.Contains(title, "\n") {
			t.Errorf("%s: bad title %q", topic, title)
		}
	}
}

var docsRef = regexp.MustCompile("`paasout docs ([a-z-]+)`")

func TestTopicFormat(t *testing.T) {
	for _, topic := range Topics() {
		s, _ := Get(topic)
		if strings.Contains(s, "\u2014") {
			t.Errorf("%s: no em dashes", topic)
		}
		if strings.Contains(s, "```") {
			t.Errorf("%s: code blocks are indented 4 spaces, not fenced", topic)
		}
		if regexp.MustCompile(`(?m)^\s*<[a-zA-Z/]`).MatchString(s) {
			t.Errorf("%s: no HTML", topic)
		}
		for _, m := range docsRef.FindAllStringSubmatch(s, -1) {
			if _, ok := Get(m[1]); !ok {
				t.Errorf("%s: refers to `paasout docs %s`, which isn't a topic", topic, m[1])
			}
		}
		lines := strings.Split(s, "\n")
		for i, line := range lines {
			code := strings.HasPrefix(line, "    ") && !strings.HasPrefix(strings.TrimSpace(line), "- ")
			if code {
				continue
			}
			// Inline code must open and close on the same line (outside code blocks), or the
			// website can't turn `paasout docs <topic>` into a link.
			if strings.Count(line, "`")%2 != 0 {
				t.Errorf("%s:%d: inline code spans a line break: %q", topic, i+1, line)
			}
		}
	}
}

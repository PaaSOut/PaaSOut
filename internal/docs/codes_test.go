package docs

import (
	iofs "io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Every error code a command can return is passed to commands.Errorf or set as an Error's
// Code. The troubleshooting topic must explain each one, so these patterns find them all.
var codeRefs = regexp.MustCompile(`Errorf\("([A-Z][A-Z_]*)"|\bCode\s*[:=]\s*"([A-Z][A-Z_]*)"`)

func errorCodes(t *testing.T) map[string][]string {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repo root not found at %s: %v", root, err)
	}
	codes := map[string][]string{}
	err = filepath.WalkDir(root, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "node_modules" || name == "site") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, m := range codeRefs.FindAllStringSubmatch(string(src), -1) {
			code := m[1] + m[2]
			codes[code] = append(codes[code], rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return codes
}

func TestTroubleshootingCoversEveryErrorCode(t *testing.T) {
	codes := errorCodes(t)
	if len(codes) < 20 {
		t.Fatalf("found only %d error codes: the search patterns are probably broken", len(codes))
	}
	page, ok := Get("troubleshooting")
	if !ok {
		t.Fatal("no troubleshooting topic")
	}
	// A code is covered when a table row's first cell names it: | `CODE` | or | `A`, `CODE` |.
	covered := map[string]bool{}
	for _, line := range strings.Split(page, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		first := strings.SplitN(line[1:], "|", 2)[0]
		for _, m := range regexp.MustCompile("`([A-Z][A-Z_]*)`").FindAllStringSubmatch(first, -1) {
			covered[m[1]] = true
		}
	}
	var missing []string
	for code, files := range codes {
		if !covered[code] {
			missing = append(missing, code+" (raised in "+strings.Join(uniq(files), ", ")+")")
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("troubleshooting.md has no row for error code %s", m)
	}
}

func uniq(s []string) []string {
	sort.Strings(s)
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

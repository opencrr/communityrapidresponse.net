package database

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// readMigration returns the contents of a migration file.
func readMigration(path string) (string, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed test path
	return string(raw), err
}

// migrationStatementsFromText strips "--" comment lines and splits on ";".
func migrationStatementsFromText(text string) []string {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "--") {
			continue
		}
		lines = append(lines, l)
	}
	var out []string
	for _, s := range strings.Split(strings.Join(lines, "\n"), ";") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// renameForScratch prefixes every occurrence of the given table (or sequence) names in a
// migration's text, longest name first so that one name never rewrites part of another.
func renameForScratch(raw, prefix string, names ...string) string {
	sorted := append([]string(nil), names...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	// Replace through placeholders so a prefixed name is never matched again.
	for i, n := range sorted {
		raw = strings.ReplaceAll(raw, n, fmt.Sprintf("\x00%d\x00", i))
	}
	for i, n := range sorted {
		raw = strings.ReplaceAll(raw, fmt.Sprintf("\x00%d\x00", i), prefix+n)
	}
	return raw
}

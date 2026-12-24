package database

import (
	"os"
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

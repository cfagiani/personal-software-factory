// Package catalog parses the Markdown catalog (features, briefs,
// architecture documents, components, decisions, standards, facts,
// exceptions and revision summaries), validates its state machine and
// answers typed queries from a resolved Git snapshot or the calling
// worktree.
//
// The catalog reads Git only; it never opens the SQLite run database, so
// artifact queries work from a fresh clone with no run state at all.
package catalog

import (
	"fmt"
	"strings"
)

// SplitFrontmatter splits a Markdown document into its YAML front matter
// and body. The document must open with a --- line; the front matter ends
// at the next --- line. Both delimiters must occupy a full line.
func SplitFrontmatter(data []byte) (front, body []byte, err error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, nil, fmt.Errorf("document must open with a --- front matter line")
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "---" {
			continue
		}
		front = []byte(strings.Join(lines[1:i], "\n"))
		body = []byte(strings.Join(lines[i+1:], "\n"))
		return front, body, nil
	}
	return nil, nil, fmt.Errorf("front matter is never closed by a --- line")
}

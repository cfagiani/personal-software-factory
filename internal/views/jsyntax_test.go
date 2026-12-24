package views_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cfagiani/personal-software-factory/internal/uibundle"
	"github.com/cfagiani/personal-software-factory/internal/views"
)

// nodeCheck runs `node --check <file>` and fails the test when the file does
// not parse as a classic JavaScript script — the same parse mode the browser
// applies to the inline <script> block of a bundled page.
func nodeCheck(t *testing.T, node, file, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--check", file).CombinedOutput()
	if err != nil {
		t.Fatalf("%s does not parse as JavaScript: %v\n%s", what, err, out)
	}
}

// TestUISourcesAndBundlesParseAsJavaScript guards the one failure class the
// rest of the suite cannot see: a syntax error in a ui/ source. The bundler
// inlines every source into a single inline <script> block per page, so one
// unbalanced parenthesis makes the whole block fail to parse in the browser —
// every view then sits on its static "Loading…" placeholder forever while the
// Go tests stay green (this actually happened once).
//
// The test checks each ui/*.js source on its own (precise file:line errors)
// and the inline script of each committed asset (what the browser actually
// parses, which also catches bundler corruption such as sources concatenated
// without a separating newline).
//
// The whole test is skipped when node is not installed: the project requires
// no Node.js toolchain to build or test, so a machine without node still
// builds, tests and ships; it just loses this lint. Install node to enable
// it.
func TestUISourcesAndBundlesParseAsJavaScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found on PATH; skipping JavaScript syntax check (install node to enable it)")
	}

	sources, err := filepath.Glob(filepath.Join("..", "..", "ui", "*.js"))
	if err != nil {
		t.Fatalf("glob ui/*.js: %v", err)
	}
	if len(sources) == 0 {
		t.Fatal("no ui/*.js sources found; the bundler inlines them into every page")
	}
	for _, src := range sources {
		t.Run(filepath.Base(src), func(t *testing.T) {
			nodeCheck(t, node, src, "ui source "+filepath.Base(src))
		})
	}

	for _, page := range uibundle.Pages {
		t.Run(page, func(t *testing.T) {
			data, err := views.Asset(page)
			if err != nil {
				t.Fatalf("asset %s: %v", page, err)
			}
			text := string(data)
			start := strings.Index(text, "<script>")
			end := strings.LastIndex(text, "</script>")
			if start < 0 || end <= start {
				t.Fatalf("committed asset %s has no inline <script> block", page)
			}
			dir := t.TempDir()
			script := filepath.Join(dir, strings.TrimSuffix(page, ".html")+".js")
			if err := os.WriteFile(script, []byte(text[start+len("<script>"):end]), 0o600); err != nil {
				t.Fatalf("write extracted script: %v", err)
			}
			nodeCheck(t, node, script,
				"inline script of committed asset "+page+" (fix the ui/ sources, then rebuild: go run ./cmd/factory-ui)")
		})
	}
}

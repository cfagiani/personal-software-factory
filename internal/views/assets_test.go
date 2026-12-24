package views_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfagiani/personal-software-factory/internal/uibundle"
	"github.com/cfagiani/personal-software-factory/internal/views"
)

// TestAssetsAreNotStale fails when the committed single-file assets no
// longer match what the ui/ sources produce: rebuild with
//
//	go run ./cmd/factory-ui
//
// and commit the result.
func TestAssetsAreNotStale(t *testing.T) {
	src := os.DirFS(filepath.Join("..", "..", "ui"))
	for _, page := range uibundle.Pages {
		fresh, err := uibundle.BundlePage(src, page)
		if err != nil {
			t.Fatalf("bundle %s: %v", page, err)
		}
		committed, err := views.Asset(page)
		if err != nil {
			t.Errorf("embedded asset %s missing: %v", page, err)
			continue
		}
		if !bytes.Equal(fresh, committed) {
			t.Errorf("committed asset %s is stale: %d bytes embedded, %d bytes from ui/ sources; run: go run ./cmd/factory-ui",
				page, len(committed), len(fresh))
		}
	}
}

// TestAssetsLoadNothingFromTheNetwork enforces the offline rule for the
// embedded pages: no external URLs anywhere in the document. The pages run
// in sandboxed MCP Apps iframes under a restrictive CSP and must render
// from their own bytes alone.
func TestAssetsLoadNothingFromTheNetwork(t *testing.T) {
	for _, page := range uibundle.Pages {
		data, err := views.Asset(page)
		if err != nil {
			t.Fatalf("asset %s: %v", page, err)
		}
		text := string(data)
		for _, forbidden := range []string{"http://", "https://", "src=\"//", "href=\"//", "url(//"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("asset %s references %q; pages must load nothing from the network", page, forbidden)
			}
		}
		// The document must be self-contained: no external script or link
		// tags survive bundling.
		if strings.Contains(text, "<script src") || strings.Contains(text, "<link ") {
			t.Errorf("asset %s loads external subresources", page)
		}
	}
}

// TestResourceURIs pins the ui:// identifiers the MCP layer registers.
func TestResourceURIs(t *testing.T) {
	for _, page := range uibundle.Pages {
		uri, err := views.ResourceURI(page)
		if err != nil {
			t.Fatalf("ResourceURI(%s): %v", page, err)
		}
		want := views.ResourceURIPrefix + page
		if uri != want {
			t.Errorf("ResourceURI(%s) = %q, want %q", page, uri, want)
		}
	}
	if _, err := views.ResourceURI("missing.html"); err == nil {
		t.Errorf("ResourceURI(missing.html) succeeded; want an error")
	}
}

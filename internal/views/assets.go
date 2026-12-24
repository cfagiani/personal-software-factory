package views

import (
	"embed"
	"fmt"
	"strings"
)

// assets holds the generated single-file HTML pages. They are committed and
// must stay reproducible from the ui/ sources: cmd/factory-ui rebuilds
// them and internal/views/assets_test.go fails when they go stale.
//
//go:embed assets
var assetFS embed.FS

// ResourceURIPrefix is the ui:// scheme location of the view resources.
const ResourceURIPrefix = "ui://factory/"

// Asset returns the generated single-file HTML page (e.g. "board.html").
func Asset(name string) ([]byte, error) {
	return assetFS.ReadFile("assets/" + name)
}

// ResourceURI maps a page asset to its ui:// resource URI, the form MCP
// Apps hosts expect in tool _meta and resources/read.
func ResourceURI(name string) (string, error) {
	if !strings.HasPrefix(name, "assets/") {
		name = "assets/" + name
	}
	if _, err := assetFS.ReadFile(name); err != nil {
		return "", fmt.Errorf("unknown view asset %q", name)
	}
	return ResourceURIPrefix + strings.TrimPrefix(name, "assets/"), nil
}

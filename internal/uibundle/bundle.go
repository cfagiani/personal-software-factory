package uibundle

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Pages are the view pages bundled from the ui/ source tree into the
// committed single-file HTML assets.
var Pages = []string{"board.html", "run.html", "catalog.html"}

const markerOpen = "/*INLINE:"

// BundledPage reports one generated asset.
type BundledPage struct {
	Name string
	Size int
}

// BundlePage renders one page from a ui/ source tree: every
// /*INLINE:name*/ marker is replaced with the contents of the named file,
// producing a fully self-contained HTML document. The pages load nothing
// from the network; inlining is what makes them work as MCP Apps resources,
// which have no server of their own to fetch assets from.
//
// Inlined content containing "</script" is refused: the marker is meant for
// script and style blocks, and a stray closing tag would break the document
// (fail closed rather than emit a page that cannot run).
func BundlePage(src fs.FS, page string) ([]byte, error) {
	data, err := fs.ReadFile(src, page)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	rest := string(data)
	for {
		i := strings.Index(rest, markerOpen)
		if i < 0 {
			out.WriteString(rest)
			return []byte(out.String()), nil
		}
		j := strings.Index(rest[i+len(markerOpen):], "*/")
		if j < 0 {
			return nil, fmt.Errorf("%s: unterminated INLINE marker", page)
		}
		name := strings.TrimSpace(rest[i+len(markerOpen) : i+len(markerOpen)+j])
		if name == "" || path.Clean(name) != name || strings.HasPrefix(name, "/") {
			return nil, fmt.Errorf("%s: invalid INLINE target %q", page, name)
		}
		content, err := fs.ReadFile(src, name)
		if err != nil {
			return nil, fmt.Errorf("%s: inline %s: %w", page, name, err)
		}
		if strings.Contains(strings.ToLower(string(content)), "</script") {
			return nil, fmt.Errorf("%s: inline %s contains \"</script\"; refusing to inline", page, name)
		}
		out.WriteString(rest[:i])
		out.Write(content)
		rest = rest[i+len(markerOpen)+j+2:]
	}
}

// WritePages bundles every page from the srcDir tree into outDir and
// reports the generated assets. It is the implementation behind the
// factory-ui build command and the stale-assets test.
func WritePages(srcDir, outDir string) ([]BundledPage, error) {
	src := os.DirFS(srcDir)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var bundled []BundledPage
	for _, page := range Pages {
		data, err := BundlePage(src, page)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(outDir, page), data, 0o644); err != nil {
			return nil, err
		}
		bundled = append(bundled, BundledPage{Name: page, Size: len(data)})
	}
	return bundled, nil
}

// Command factory-ui bundles the ui/ page sources into the committed
// single-file HTML assets under internal/views/assets.
//
// The generated assets are committed; contributors rebuild them with
//
//	go run ./cmd/factory-ui
//
// after editing anything under ui/. The stale-assets test in
// internal/views fails when the committed assets no longer match the
// sources. No Node.js or npm is involved at any point.
//
// (The bundling logic lives in internal/uibundle so this command does not
// depend on the embedded assets existing yet.)
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/cfagiani/personal-software-factory/internal/uibundle"
)

func main() {
	src := flag.String("src", "ui", "source directory of the page files")
	out := flag.String("out", "internal/views/assets", "output directory for the generated pages")
	flag.Parse()

	bundled, err := uibundle.WritePages(*src, *out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "factory-ui:", err)
		os.Exit(1)
	}
	for _, page := range bundled {
		fmt.Printf("%s (%d bytes)\n", page.Name, page.Size)
	}
}

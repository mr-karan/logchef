// Command parity-matrix prints the Markdown capability matrix generated from
// internal/parity/manifest.json.
package main

import (
	"fmt"
	"os"

	"github.com/mr-karan/logchef/internal/parity"
)

func main() {
	entries, err := parity.LoadManifest()
	if err != nil {
		fmt.Fprintf(os.Stderr, "parity-matrix: %v\n", err)
		os.Exit(1)
	}
	if err := parity.RenderMarkdownMatrix(os.Stdout, entries); err != nil {
		fmt.Fprintf(os.Stderr, "parity-matrix: %v\n", err)
		os.Exit(1)
	}
}

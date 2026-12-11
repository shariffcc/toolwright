// Command brandgen regenerates every logo asset from internal/brand.
//
//	go run ./cmd/brandgen -out assets/brand   (or: make brand)
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/shariffcc/toolwright/internal/brand"
)

func main() {
	out := flag.String("out", "assets/brand", "output directory")
	flag.Parse()
	if err := brand.WriteAssets(*out); err != nil {
		fmt.Fprintln(os.Stderr, "brandgen:", err)
		os.Exit(1)
	}
	fmt.Println("brandgen: wrote", *out)
}

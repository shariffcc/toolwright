// Command gendocs generates man pages and shell completions for packaging.
//
//	go run ./cmd/gendocs -out packaging
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/shariffcc/toolwright/internal/cli"
)

func main() {
	out := flag.String("out", "packaging", "output directory")
	flag.Parse()

	if err := cli.GenerateDocs(*out); err != nil {
		fmt.Fprintln(os.Stderr, "gendocs:", err)
		os.Exit(1)
	}
	fmt.Println("gendocs: wrote", *out+"/man and", *out+"/completions")
}

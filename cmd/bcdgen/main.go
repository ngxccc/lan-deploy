package main

import (
	"fmt"
	"os"

	"lan-deploy/internal/bcdgen"
)

func main() {
	if err := bcdgen.Run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "bcdgen: %v\n", err)
		os.Exit(1)
	}
}

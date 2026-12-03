package main

import (
	"os"

	"github.com/ingrest-dev/ingrest/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}

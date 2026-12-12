package main

import (
	"os"

	"github.com/autobrr/brrito/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}

package main

import (
	"os"

	"github.com/autobrr/bale/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}

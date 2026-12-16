package main

import (
	"os"

	"agyctl/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}

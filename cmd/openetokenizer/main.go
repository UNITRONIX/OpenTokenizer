package main

import (
	"os"

	"github.com/UNITRONIX/OpenTokenizer/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}

package main

import (
	"os"

	"github.com/whynpc9/dbark/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}

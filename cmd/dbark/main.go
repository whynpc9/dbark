package main

import (
	"os"

	"github.com/whynpc9/dbark/internal/cli"
)

func main() {
	// Reserve the original stream for CLI JSON. Some database drivers
	// use fmt.Println on protocol errors, including a lost connection
	// while describing a statement. Those messages may contain values.
	output := os.Stdout
	sink, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(cli.Unsafe)
	}
	os.Stdout = sink
	os.Exit(cli.Run(os.Args[1:], output, os.Stderr))
}

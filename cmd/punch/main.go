// Command punch is the punchcard command line client. It talks to a punchcard
// server through the JSON API using a personal API key and is designed to be
// friendly for both humans and automation (use --json for stable output).
package main

import (
	"os"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

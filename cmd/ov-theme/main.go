// Command ov-theme authors and validates declarative Omniview themes.
package main

import (
	"context"
	"os"

	"github.com/omniviewdev/plugin-sdk/pkg/theme/cli"
)

func main() {
	os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

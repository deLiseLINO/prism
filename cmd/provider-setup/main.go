// Command provider-setup adds a provider to omp and OpenCode from a personal
// setup link. People run it through npx.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/deLiseLINO/prism/internal/integrations"
	"github.com/deLiseLINO/prism/internal/providersetup"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	o := providersetup.Options{Env: integrations.Environ(os.Environ()), Home: home, Out: os.Stdout}
	switch {
	case len(args) == 1 && args[0] != "remove":
		return providersetup.Add(ctx, o, args[0])
	case len(args) == 2 && args[0] == "remove":
		return providersetup.Remove(ctx, o, args[1])
	}
	return fmt.Errorf("usage: <setup link>\n       remove <setup link>")
}

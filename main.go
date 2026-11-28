package main

import (
	"fmt"
	"os"

	"github.com/dymmer-code/dym/cmd"
)

func main() {
	// `dym <name> ...` runs the plugin dym-<name> when there is one (see cmd.RunPlugin); it does not return when it does.
	if handled, err := cmd.RunPlugin(cmd.Dependencies{}, os.Args[1:]); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := cmd.NewRootCommand(cmd.Dependencies{}).Execute(); err != nil {
		os.Exit(1)
	}
}

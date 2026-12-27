package main

import (
	"os"

	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func main() {
	i18n.SetLang(i18n.Resolve(os.Args[1:], os.Getenv))

	// cobra already prints the error (with its usage hint) to stderr.
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

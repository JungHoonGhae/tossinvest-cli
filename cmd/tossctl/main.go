package main

import (
	"os"

	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == telemetry.SenderArg {
		telemetry.RunSender(os.Stdin)
		return
	}

	i18n.SetLang(i18n.Resolve(os.Args[1:], os.Getenv))

	// The error is already on stderr.
	if err := execute(newRootCmd()); err != nil {
		os.Exit(1)
	}
}

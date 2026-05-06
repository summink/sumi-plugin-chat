package main

import (
	_ "embed"
	"fmt"
	"os"
	"strconv"

	"github.com/InkShaStudio/go-command"
	common "github.com/summink/sumi-common-command"
)

//go:embed manifest.json
var manifest []byte

func init() {
	if manifest, err := common.LoadManifestByByte(manifest); err != nil {
		panic(err.Error())
	} else {
		common.LoadManifest(manifest)
	}
}

func mainCommand() *command.SCommand {
	port := command.
		NewCommandArg[string]("port").
		ChangeDescription("local web server port").
		ChangeValue("7860")

	cmd := command.
		NewCommand("chat").
		ChangeDescription("start local AI chat web service").
		AddArgs(port).
		RegisterHandler(func(cmd *command.SCommand) {
			value, err := strconv.Atoi(port.Value)
			if err != nil || value < 1 || value > 65535 {
				fmt.Fprintf(os.Stderr, "invalid port: %q\n", port.Value)
				os.Exit(1)
			}

			if err := runServer(value); err != nil {
				fmt.Fprintf(os.Stderr, "chat server failed: %v\n", err)
				os.Exit(1)
			}
		})

	return cmd
}

func main() {
	cmd := mainCommand()

	caller := command.RegisterCommand(common.WithCommand(cmd))

	caller.Execute()
}

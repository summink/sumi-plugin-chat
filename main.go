package main

import (
	_ "embed"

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

func main() {
	cmd := buildChatCommand()

	caller := command.RegisterCommand(common.WithCommand(cmd))

	caller.Execute()
}

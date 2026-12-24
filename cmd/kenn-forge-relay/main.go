package main

import (
	"os"

	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/activityrelay/relaycli"
)

var version = "dev"

func main() {
	os.Exit(relaycli.Main(os.Args[1:], version, new(activityrelay.Broadcaster)))
}

package main

import (
	"context"
	"fmt"
	"os"

	"go.kenn.io/forge/internal/devephemeral"
)

func main() {
	if err := devephemeral.Run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "dev-ephemeral: %v\n", err)
		os.Exit(1)
	}
}

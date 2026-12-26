//go:build windows

package devephemeral

import (
	"context"
	"errors"
)

func Run(context.Context, []string) error {
	return errors.New("not supported on Windows")
}

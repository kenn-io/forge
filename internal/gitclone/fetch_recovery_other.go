//go:build !darwin

package gitclone

func shortProcessName(int32) (string, bool) {
	return "", false
}

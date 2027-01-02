package worktreegit

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrPathNotRegular means the path is neither a regular file nor a symlink.
var ErrPathNotRegular = errors.New("worktree path is not a regular file or symlink")

// OpenedPath is a regular file opened inside a worktree, or a symlink's target.
type OpenedPath struct {
	File          *os.File
	Info          os.FileInfo
	SymlinkTarget string
}

// OpenPath opens relative without leaving root.
func OpenPath(root, relative string) (*OpenedPath, error) {
	rooted, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer rooted.Close()

	path := filepath.FromSlash(relative)
	info, err := rooted.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, readErr := rooted.Readlink(path)
		if readErr != nil {
			return nil, readErr
		}
		return &OpenedPath{SymlinkTarget: target}, nil
	}
	if !info.Mode().IsRegular() {
		return nil, ErrPathNotRegular
	}
	file, err := openRootedFile(rooted, path)
	if err != nil {
		return nil, err
	}
	openedInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		_ = file.Close()
		return nil, ErrPathNotRegular
	}
	return &OpenedPath{File: file, Info: openedInfo}, nil
}

// OpenRegularFollowingLinks opens relative as a regular file inside root,
// following relative symbolic links that stay within root.
func OpenRegularFollowingLinks(root, relative string) (*os.File, os.FileInfo, error) {
	rooted, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	defer rooted.Close()

	path := filepath.FromSlash(relative)
	file, err := openRootedFile(rooted, path)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, ErrPathNotRegular
	}
	return file, info, nil
}

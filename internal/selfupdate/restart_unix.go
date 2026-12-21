//go:build !windows

package selfupdate

import (
	"os"
	"syscall"
)

func replace(target, staged, backup string) error {
	// 保留旧 inode，原路径始终可执行。
	link := staged + ".previous"
	if err := os.Link(target, link); err != nil {
		return err
	}
	defer os.Remove(link)
	if err := os.Rename(link, backup); err != nil {
		return err
	}
	return os.Rename(staged, target)
}

func restart(path string) error {
	return syscall.Exec(path, os.Args, os.Environ())
}

package selfupdate

import (
	"errors"
	"os"
	"os/exec"
)

// Windows 允许移动运行中的 exe，但不能直接覆盖它。
func replace(target, staged, backup string) error {
	if err := os.Rename(target, backup); err != nil {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		return errors.Join(err, os.Rename(backup, target))
	}
	return nil
}

func restart(path string) error {
	cmd := exec.Command(path, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Start()
}

//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

func checkProfileOwner(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("the directory must be owned by the current user and private (0700)")
	}
	return nil
}

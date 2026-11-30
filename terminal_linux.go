package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func flushTerminalInput(input *os.File) error {
	return unix.IoctlSetInt(int(input.Fd()), unix.TCFLSH, unix.TCIFLUSH)
}

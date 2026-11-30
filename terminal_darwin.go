package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func flushTerminalInput(input *os.File) error {
	const readQueue = 1 // Darwin FREAD.
	return unix.IoctlSetPointerInt(int(input.Fd()), unix.TIOCFLUSH, readQueue)
}

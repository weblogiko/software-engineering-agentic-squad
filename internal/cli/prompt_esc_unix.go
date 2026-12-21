//go:build unix

package cli

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func waitSelectByte(in *os.File) bool {
	pfd := []unix.PollFd{{Fd: int32(in.Fd()), Events: unix.POLLIN}}
	n, err := unix.Poll(pfd, int((50 * time.Millisecond).Milliseconds()))
	return err == nil && n > 0
}

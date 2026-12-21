//go:build !unix

package cli

import "os"

func waitSelectByte(in *os.File) bool {
	_ = in
	return true
}

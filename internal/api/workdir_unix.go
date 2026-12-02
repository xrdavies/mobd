//go:build !windows

package api

import (
	"os"
	"syscall"
)

func workdirOwned(_ string, info os.FileInfo) (bool, error) {
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Geteuid()), nil
}

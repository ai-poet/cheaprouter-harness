package core

import (
	"io/fs"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func fileNativeVersion(_ *os.File, metadata fs.FileInfo) (any, any, error) {
	stat := metadata.Sys().(*syscall.Stat_t)
	created := fileVersionTime(time.Unix(stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec))
	return created, []any{uint32(stat.Mode), stat.Ctimespec.Sec, stat.Ctimespec.Nsec}, nil
}

func renameExclusive(src int, from string, dst int, to string) error {
	return unix.RenameatxNp(src, from, dst, to, unix.RENAME_EXCL)
}

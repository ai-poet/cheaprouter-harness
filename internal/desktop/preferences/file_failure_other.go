//go:build !windows

package preferences

import (
	"errors"
	"syscall"
)

func fileFailureReason(err error) string {
	if errors.Is(err, syscall.ENOSPC) {
		return "no_space"
	}
	return "other"
}

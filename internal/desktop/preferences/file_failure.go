package preferences

import (
	"errors"
	"os"
)

// FileFailureReason classifies file operations without exposing a path.
func FileFailureReason(err error) string {
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, os.ErrNotExist):
		return "not_found"
	case errors.Is(err, os.ErrExist):
		return "already_exists"
	default:
		return fileFailureReason(err)
	}
}

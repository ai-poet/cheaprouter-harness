package preferences

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestFileFailureReason(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("open: %w", os.ErrPermission), "permission_denied"},
		{fmt.Errorf("open: %w", os.ErrNotExist), "not_found"},
		{fmt.Errorf("open: %w", os.ErrExist), "already_exists"},
		{errors.New("unclassified"), "other"},
		{nil, "other"},
	} {
		if got := FileFailureReason(test.err); got != test.want {
			t.Fatalf("FileFailureReason(%v) = %q, want %q", test.err, got, test.want)
		}
	}
}

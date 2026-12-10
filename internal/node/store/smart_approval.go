package store

import "context"

type smartApprovalKey struct{}

// WithSmartApproval sets whether opt-in Smart approval (PermissionSmart) is
// enabled in store admission, workspace auto-approval, and approval-notice
// suppression. Defaults to false.
func WithSmartApproval(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, smartApprovalKey{}, enabled)
}

// SmartApprovalEnabled reports whether Smart approval is enabled on ctx.
// Defaults to false so the feature stays opt-in and kill-switchable.
func SmartApprovalEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(smartApprovalKey{}).(bool)
	return enabled
}

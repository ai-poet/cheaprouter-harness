package moduleapi

import "context"

// ModuleServiceProvider opens a service for the Node profile. The context is
// canceled when the Node stops or startup fails.
type ModuleServiceProvider interface {
	OpenModuleService(ctx context.Context, profilePath string) (ModuleService, error)
}

// ModuleService owns module resources for one Node profile. Close must stop
// its workers and release its resources before returning.
type ModuleService interface {
	Close() error
}

// ProfileModuleService declares support for authenticated profile-scoped calls
// without a project. Node does not consume this declaration or route module
// service calls yet.
type ProfileModuleService interface {
	ModuleService
	AllowProfileScope() bool
}

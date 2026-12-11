//go:build !darwin && !windows

package updater

const unsupported = "desktop updates are unavailable for this platform"

func systemVersion() (string, error) { return "", failure("updates_platform", unsupported) }

func installedBundle() (string, error) { return "", failure("updates_platform", unsupported) }

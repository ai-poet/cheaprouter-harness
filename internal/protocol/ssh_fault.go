package protocol

// HostUpdateStage accepts only complete, fixed diagnostics. Neither controller
// UI nor telemetry should interpolate remote command output. Keep these as
// messages rather than adding wire enum values older controllers cannot read.
func HostUpdateStage(message string) string {
	switch message {
	case "Host preflight checks failed", "Host update failed during preflight checks",
		"Host update failed during installation recheck", "managed Host identity could not be verified",
		"installed Host version could not be verified":
		return "host_check"
	case "Host update failed during release selection", "Host release discovery failed",
		"Host release metadata could not be read", "Host release metadata is invalid",
		"Host release has no stable version", "Host release discovery exceeds its page limit":
		return "release_check"
	case "Host update failed during installer download", "Host update failed during package download":
		return "download"
	case "Host update failed during installer verification", "Host update failed during checksum verification", "Host update failed during package validation":
		return "verification"
	case "Host update failed during service stop", "Host update failed during service start":
		return "restart"
	case "Host update failed during staging directory creation", "Host update failed during package extraction",
		"Host update failed during installation lock acquisition", "Host update failed during backup preparation",
		"Host update failed during program replacement", "Host installation command failed":
		return "installation"
	}
	return ""
}

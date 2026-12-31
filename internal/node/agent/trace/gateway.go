package trace

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
)

func trustedGatewayOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.Path != "" && u.Path != "/" {
		return ""
	}
	return "https://" + strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
}

// Only the transport clone carries this header: net/http cannot copy it
// from the original request to a redirect. SDK clients also refuse redirects.
func (a *Attempt) GatewayRequest(r *http.Request) *http.Request {
	if a == nil || a.scope.GatewayEnabled == nil || !a.scope.GatewayEnabled() || a.scope.Enabled != nil && !a.scope.Enabled() {
		return r
	}
	u := r.URL
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || r.Response != nil || r.Host != "" && !strings.EqualFold(r.Host, u.Host) {
		return r
	}
	origin := "https://" + strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	primary := trustedGatewayOrigin(cheapauth.DefaultEndpoint())
	cdn := trustedGatewayOrigin(cheapauth.CDNEndpointURL())
	if origin != primary && origin != cdn {
		return r
	}
	copy := r.Clone(r.Context())
	copy.Header.Set("X-Sailry-Trace-Id", a.request)
	return copy
}

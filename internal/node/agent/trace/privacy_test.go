package trace

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
)

func TestGatewayCorrelationStaysOnTrustedTransportClone(t *testing.T) {
	t.Setenv(cheapauth.EnvEndpoint, "")
	t.Setenv(cheapauth.EnvCDNEndpoint, "")
	const header = "X-Sailry-Trace-Id"
	enabled := false
	a := Attempt{request: "request-1", scope: Scope{GatewayEnabled: func() bool { return enabled }}}
	for _, tc := range []struct {
		url, host          string
		on, redirect, want bool
	}{
		{"https://cheaprouter.site/v1", "", false, false, false},
		{"https://cheaprouter.site/v1", "", true, false, true},
		{"https://CDN.cheaprouter.site:443/path", "", true, false, true},
		{"http://cheaprouter.site", "", true, false, false},
		{"https://cheaprouter.site:8443", "", true, false, false},
		{"https://cheaprouter.site.example.org", "", true, false, false},
		{"https://user@cheaprouter.site", "", true, false, false},
		{"https://cheaprouter.site", "other.example", true, false, false},
		{"https://cheaprouter.site", "", true, true, false},
	} {
		enabled = tc.on
		r, err := http.NewRequest("POST", tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.host != "" {
			r.Host = tc.host
		}
		if tc.redirect {
			r.Response = &http.Response{}
		}
		wire := a.GatewayRequest(r)
		if r.Header.Get(header) != "" || (wire.Header.Get(header) == a.request) != tc.want {
			t.Errorf("%+v: %v", tc, wire.Header)
		}
	}

	t.Run("follows env overrides", func(t *testing.T) {
		t.Setenv(cheapauth.EnvEndpoint, "https://custom.example.org/")
		t.Setenv(cheapauth.EnvCDNEndpoint, "https://edge.example.org:443")
		enabled = true
		for _, tc := range []struct {
			url  string
			want bool
		}{
			{"https://custom.example.org/v1", true},
			{"https://EDGE.example.org/v1", true},
			{"https://cheaprouter.site/v1", false},
		} {
			r, err := http.NewRequest("POST", tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			wire := a.GatewayRequest(r)
			if (wire.Header.Get(header) == a.request) != tc.want {
				t.Errorf("%s: got %q want=%t", tc.url, wire.Header.Get(header), tc.want)
			}
		}
	})
}

func TestCredentialShapesAndTransportEchoes(t *testing.T) {
	for _, v := range []string{"Basic Zm9vOmJhcg==", "github_pat_sentinel", "gho_sentinel", "glpat-sentinel", "xoxb-sentinel", "AIzaSy_example", "eyJhbGciOiJub25lIn0.eyJzdWIiOiIxIn0.signature"} {
		if scrub(v, nil) != mask {
			t.Errorf("unmasked shape %q", v)
		}
	}
	scope := Scope{Profile: t.TempDir(), Session: "s"}
	a := scope.Begin("r", 1)
	body := `{"message":"adapter-value opaque-cookie", "private_key":"bare-value"}`
	a.Request(http.Header{"Authorization": {"Bearer adapter-value"}, "Cookie": {"sid=opaque-cookie"}}, []byte(body))
	a.Finish(Facts{})
	got := readGZ(t, filepath.Join(scope.Profile, "traces", "s", "bodies", "r-1.req.gz"))
	for _, v := range []string{"adapter-value", "opaque-cookie", "bare-value"} {
		if strings.Contains(got, v) {
			t.Fatalf("secret persisted: %s", got)
		}
	}
}

func TestFragmentedStreamCredentialsOmitBody(t *testing.T) {
	for _, parts := range [][2]string{{"actual-", "credential"}, {"github_", "pat_value"}} {
		b := []byte("data: {\"delta\":{\"content\":\"" + parts[0] + "\"}}\n\ndata: {\"delta\":{\"content\":\"" + parts[1] + "\"}}\n\n")
		if _, ok := redactSSE(b, []string{"actual-credential"}); ok {
			t.Fatal("reconstructible credential retained")
		}
	}
}

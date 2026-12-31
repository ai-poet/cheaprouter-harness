package cheapauth

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestDefaultEndpoints(t *testing.T) {
	t.Setenv(EnvEndpoint, "")
	t.Setenv(EnvCDNEndpoint, "")

	if PrimaryEndpoint != "https://cheaprouter.site" {
		t.Fatalf("PrimaryEndpoint = %q, want https://cheaprouter.site", PrimaryEndpoint)
	}
	if CDNEndpoint != "https://cdn.cheaprouter.site" {
		t.Fatalf("CDNEndpoint = %q, want https://cdn.cheaprouter.site", CDNEndpoint)
	}
	if got := DefaultEndpoint(); got != "https://cheaprouter.site" {
		t.Fatalf("DefaultEndpoint() = %q, want https://cheaprouter.site", got)
	}
	if got := CDNEndpointURL(); got != "https://cdn.cheaprouter.site" {
		t.Fatalf("CDNEndpointURL() = %q, want https://cdn.cheaprouter.site", got)
	}
	if got := BuiltInEndpoints(); !slices.Equal(got, []string{"https://cheaprouter.site", "https://cdn.cheaprouter.site"}) {
		t.Fatalf("BuiltInEndpoints() = %v", got)
	}
}

func TestEndpointEnvironmentOverrides(t *testing.T) {
	t.Run("valid values trimmed and normalized", func(t *testing.T) {
		t.Setenv(EnvEndpoint, "  https://login.example.org///  ")
		t.Setenv(EnvCDNEndpoint, "\thttps://edge.example.org/\n")

		if got := DefaultEndpoint(); got != "https://login.example.org" {
			t.Fatalf("DefaultEndpoint() = %q, want https://login.example.org", got)
		}
		if got := CDNEndpointURL(); got != "https://edge.example.org" {
			t.Fatalf("CDNEndpointURL() = %q, want https://edge.example.org", got)
		}
		if got := BuiltInEndpoints(); !slices.Equal(got, []string{"https://login.example.org", "https://edge.example.org"}) {
			t.Fatalf("BuiltInEndpoints() = %v", got)
		}
		cfg := DefaultGatewayOriginConfig()
		if got := cfg.Origin(); got != "https://login.example.org" {
			t.Fatalf("cfg.Origin() = %q, want https://login.example.org", got)
		}
		if got := cfg.NodeLabel("https://login.example.org"); got.Kind != NodeLabelPrimary {
			t.Fatalf("NodeLabel(primary) = %+v, want NodeLabelPrimary", got)
		}
		if got := cfg.NodeLabel("https://edge.example.org"); got.Kind != NodeLabelBuiltInCDN {
			t.Fatalf("NodeLabel(cdn) = %+v, want NodeLabelBuiltInCDN", got)
		}
	})

	t.Run("invalid values fall back to defaults", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"   ",
			"not-a-url",
			"ftp://bad.example.org",
			"https://user:pass@bad.example.org",
			"https://bad.example.org?query=1",
			"https://bad.example.org#fragment",
		} {
			t.Setenv(EnvEndpoint, bad)
			t.Setenv(EnvCDNEndpoint, bad)
			if got := DefaultEndpoint(); got != PrimaryEndpoint {
				t.Errorf("DefaultEndpoint() with %q = %q, want %q", bad, got, PrimaryEndpoint)
			}
			if got := CDNEndpointURL(); got != CDNEndpoint {
				t.Errorf("CDNEndpointURL() with %q = %q, want %q", bad, got, CDNEndpoint)
			}
		}
	})

	t.Run("login flow and URL follow CHEAPROUTER_ENDPOINT", func(t *testing.T) {
		t.Setenv(EnvEndpoint, "https://custom.cheaprouter.example/")
		svc, err := NewService(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		flow, err := svc.StartManualLogin(DefaultEndpoint())
		if err != nil {
			t.Fatal(err)
		}
		defer flow.Close()
		if flow.Endpoint() != "https://custom.cheaprouter.example" {
			t.Fatalf("flow.Endpoint() = %q", flow.Endpoint())
		}
		loginURL := flow.LoginURL()
		wantPrefix := "https://custom.cheaprouter.example/auth/paseo?endpoint=" + url.QueryEscape("https://custom.cheaprouter.example")
		if !strings.HasPrefix(loginURL, wantPrefix) {
			t.Fatalf("LoginURL() = %q, want prefix %q", loginURL, wantPrefix)
		}
	})
}

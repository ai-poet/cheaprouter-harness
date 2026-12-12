package imagestudio

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestResolveImageURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ raw, base, want string }{
		{"/a.png", "https://gw.example", "https://gw.example/a.png"},
		{"files/a.png", "https://gw.example/v1/", "https://gw.example/v1/files/a.png"},
		{"./a.png", "https://gw.example", "https://gw.example/a.png"},
		{"//cdn.example/a.png", "http://gw.example", "http://cdn.example/a.png"},
		{"https://cdn.example/a.png?sig=%2B", "", "https://cdn.example/a.png?sig=%2B"},
		{"DATA:;base64,YQ==", "", "DATA:;base64,YQ=="},
	} {
		got, err := ResolveImageURL(tc.raw, tc.base)
		if err != nil || got != tc.want {
			t.Errorf("ResolveImageURL(%q, %q) = %q, %v, want %q", tc.raw, tc.base, got, err, tc.want)
		}
	}
}

func TestSaveOutputsAt(t *testing.T) {
	t.Parallel()
	png := testPNGBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Error("expected an unauthenticated GET for the output")
		}
		if r.URL.Path != "/abs.png" && r.URL.Path != "/rel.png" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(png)
	}))
	defer srv.Close()

	b64 := base64.StdEncoding.EncodeToString(png)
	outputs := []ImageOutput{
		{Source: ImageSource{URL: srv.URL + "/abs.png"}},
		{Source: ImageSource{URL: "/rel.png"}},
		{Source: ImageSource{URL: "data:image/png;base64," + b64}},
		{Source: ImageSource{URL: "DATA:; BASE64 , " + b64[:4] + " \n" + b64[4:]}},
		{Source: ImageSource{Base64: base64.RawStdEncoding.EncodeToString(png), URL: "file:///ignored"}},
	}
	paths, saveErr := NewClient().SaveOutputsAt(t.Context(), outputs, t.TempDir(), "image", OutputSource{BaseURL: srv.URL})
	if saveErr != nil || len(paths) != len(outputs) {
		t.Fatalf("SaveOutputsAt returned %v, %v", paths, saveErr)
	}
	for _, path := range paths {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, png) {
			t.Errorf("saved image %q differs from the source, read error = %v", path, err)
		}
	}
}

func TestImageURLErrors(t *testing.T) {
	t.Parallel()
	client := NewClient()
	for _, tc := range []struct{ raw, base, reason string }{
		{"", "", "image URL is empty"},
		{"file:///etc/passwd", "", `scheme "file"`},
		{"file-service://abc", "https://gw.example", `scheme "file-service"`},
		{"/x.png", "", "relative"},
		{"files/a.png", "not a gateway", "relative"},
		{"//cdn.example/a.png", "ftp://gw.example", "relative"},
		{"https:///a.png", "", "host"},
	} {
		out := ImageOutput{Source: ImageSource{URL: tc.raw}}
		_, err := client.SaveOutputsAt(t.Context(), []ImageOutput{out}, t.TempDir(), "image", OutputSource{BaseURL: tc.base})
		if err == nil || err.Kind != ErrOther || !strings.Contains(err.Message, tc.reason) || !strings.Contains(err.Message, tc.raw) {
			t.Errorf("unexpected error for %q with base %q: %v", tc.raw, tc.base, err)
		}
	}
}

func TestParseDataURI(t *testing.T) {
	t.Parallel()
	outputs, err := ParseOutputs([]byte(`{"data":[{"url":"DaTa:image/png;BASE64,YQ=="},{"url":"data:image/png,YQ=="}]}`), "")
	if err != nil || len(outputs) != 2 || outputs[0].Source.Base64 == "" {
		t.Fatalf("unexpected data URI outputs: %+v, %v", outputs, err)
	}
	client := NewClient()
	got, err := client.DecodeOutput(t.Context(), outputs[0])
	if err != nil || string(got.Data) != "a" {
		t.Fatalf("decoded data = %q, %v", got.Data, err)
	}
	_, err = client.DecodeOutput(t.Context(), outputs[1])
	if err == nil || err.Kind != ErrOther || !strings.Contains(err.Message, "base64") {
		t.Fatalf("expected a non-base64 data URI error, got %v", err)
	}
}

func TestCompletedEventImageBatch(t *testing.T) {
	for _, event := range []string{"event: image_generation.completed\n", ""} {
		body := []byte(event + "data: " + `{"data":[{"b64_json":"YQ=="},{"url":"/b.png"}]}` + "\n\n")
		outputs, err := ParseOutputs(body, "")
		if err != nil || len(outputs) != 2 || outputs[0].Source.Base64 != "YQ==" || outputs[1].Source.URL != "/b.png" {
			t.Fatalf("completed event outputs = %+v, error = %v", outputs, err)
		}
	}
}

// The web canvas never downloads a task output from the URL stored in the task
// record: it asks the gateway for (task, index) with the submitting key. That
// keeps working when the record names storage the client cannot reach.
func TestTaskOutputDownloadsThroughGatewayContentEndpoint(t *testing.T) {
	t.Parallel()
	png := testPNGBytes(t)
	var contentAuth, contentAccept string
	var recordHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/images/tasks/imgtask/outputs/0/content":
			contentAuth = r.Header.Get("Authorization")
			contentAccept = r.Header.Get("Accept")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		case "/files/0.png":
			recordHits++
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient()
	paths, imgErr := client.SaveOutputsAt(t.Context(), []ImageOutput{
		{Source: ImageSource{URL: srv.URL + "/files/0.png"}, TaskIndex: 0},
	}, t.TempDir(), "out", OutputSource{BaseURL: srv.URL, APIKey: "sk-gateway-secret", TaskID: "imgtask"})
	if imgErr != nil || len(paths) != 1 {
		t.Fatalf("save = %v, %v", paths, imgErr)
	}
	if contentAuth != "Bearer sk-gateway-secret" || contentAccept != "image/*" {
		t.Fatalf("content request headers: auth=%q accept=%q", contentAuth, contentAccept)
	}
	if recordHits != 0 {
		t.Fatalf("the record URL was fetched %d times", recordHits)
	}
	if got, err := os.ReadFile(paths[0]); err != nil || !bytes.Equal(got, png) {
		t.Fatalf("saved bytes differ: %v", err)
	}
}

// Without a task to address, the standalone helper downloads the URL directly
// and never authenticates it, exactly like the web canvas.
func TestStandaloneURLDownloadSendsNoAuth(t *testing.T) {
	t.Parallel()
	png := testPNGBytes(t)
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write(png)
	}))
	defer srv.Close()

	paths, imgErr := NewClient().SaveOutputsAt(t.Context(), []ImageOutput{
		{Source: ImageSource{URL: srv.URL + "/a.png"}},
	}, t.TempDir(), "out", OutputSource{BaseURL: srv.URL, APIKey: "sk-gateway-secret"})
	if imgErr != nil || len(paths) != 1 {
		t.Fatalf("save = %v, %v", paths, imgErr)
	}
	if auth != "" {
		t.Fatalf("standalone url download leaked auth %q", auth)
	}
}

// A rejected download names the host it tried, so a gateway 403 is not
// mistaken for a malformed URL.
func TestDownloadFailureNamesHost(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := NewClient().SaveOutputsAt(t.Context(), []ImageOutput{
		{Source: ImageSource{URL: "/v1/images/tasks/x/outputs/0/content"}},
	}, t.TempDir(), "out", OutputSource{BaseURL: srv.URL, APIKey: "sk-test"})
	if err == nil || err.Kind != ErrNetwork || err.Status != http.StatusForbidden {
		t.Fatalf("error = %+v", err)
	}
	if host := strings.TrimPrefix(srv.URL, "http://"); !strings.Contains(err.Message, host) {
		t.Fatalf("message %q does not name %q", err.Message, host)
	}
}

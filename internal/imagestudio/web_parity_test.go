package imagestudio

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
)

// parityAuth points a runner at one throwaway gateway with one group.
func parityAuth(t *testing.T, origin, key string) *fakeAuthProvider {
	t.Helper()
	return &fakeAuthProvider{
		signedIn:   true,
		origin:     origin,
		candidates: []cheapauth.ImageGroup{{GroupID: 1, Name: "web-parity"}},
		keys:       map[int64]string{1: key},
	}
}

// The web canvas posts a generation as POST /v1/images/generations/async with
// a bearer key and exactly {model,prompt,size,n,quality?}: no stream (the
// gateway rejects it for async tasks) and no response_format.
func TestAsyncSubmitMatchesWebCanvasRequest(t *testing.T) {
	var (
		mu             sync.Mutex
		gotMethod      string
		gotPath        string
		gotAuth        string
		gotContentType string
		gotBody        map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations/async":
			mu.Lock()
			gotMethod, gotPath = r.Method, r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotContentType = r.Header.Get("Content-Type")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"imgtask_web","task_id":"imgtask_web","status":"processing","created_at":1700000000,"expires_at":1700003600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/images/tasks/imgtask_web":
			_, _ = w.Write([]byte(`{"status":"completed","result":{"data":[{"b64_json":"YQ=="}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	runner := NewRunner(newTestClient(5*time.Millisecond, 5*time.Second), parityAuth(t, srv.URL, "sk-web-parity"), nil, nil)
	if _, imgErr := runner.Run(t.Context(), GenerateSpec{
		Channel: ChannelCheapRouter,
		Model:   "gpt-image-2",
		Prompt:  "a harbor at dusk",
		Size:    "1024x1536",
		Quality: "high",
		Count:   2,
	}, RunOptions{}); imgErr != nil {
		t.Fatalf("run failed: %v", imgErr)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotMethod != http.MethodPost || gotPath != "/v1/images/generations/async" {
		t.Fatalf("submit = %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer sk-web-parity" {
		t.Fatalf("submit auth = %q", gotAuth)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Fatalf("submit content-type = %q", gotContentType)
	}
	if len(gotBody) != 5 {
		t.Fatalf("submit body = %v, want exactly model/prompt/size/n/quality", gotBody)
	}
	for key, want := range map[string]any{
		"model":   "gpt-image-2",
		"prompt":  "a harbor at dusk",
		"size":    "1024x1536",
		"quality": "high",
		"n":       float64(2),
	} {
		if got, ok := gotBody[key]; !ok || got != want {
			t.Errorf("submit body[%q] = %v (present=%v), want %v", key, got, ok, want)
		}
	}
}

// The web canvas sends one source image as "image" and several as "image[]",
// with model/prompt/size/n in the same multipart form.
func TestAsyncEditMultipartMatchesWebCanvas(t *testing.T) {
	ref := testPNGBytes(t)
	for _, tc := range []struct {
		name        string
		refs        int
		wantImage   int
		wantBracket int
	}{
		{name: "one source uses image", refs: 1, wantImage: 1},
		{name: "several sources use image[]", refs: 2, wantBracket: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var imageParts, bracketParts int
			var formModel, formPrompt, formSize, formN string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/images/edits/async":
					if err := r.ParseMultipartForm(16 << 20); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					imageParts = len(r.MultipartForm.File["image"])
					bracketParts = len(r.MultipartForm.File["image[]"])
					formModel, formPrompt = r.FormValue("model"), r.FormValue("prompt")
					formSize, formN = r.FormValue("size"), r.FormValue("n")
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"task_id":"imgtask_edit"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/images/tasks/imgtask_edit":
					_, _ = w.Write([]byte(`{"status":"completed","result":{"data":[{"b64_json":"YQ=="}]}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			refs := make([]ReferenceImage, 0, tc.refs)
			for i := 0; i < tc.refs; i++ {
				refs = append(refs, ReferenceImage{Filename: fmt.Sprintf("src-%d.png", i), MimeType: "image/png", Data: ref})
			}
			runner := NewRunner(newTestClient(5*time.Millisecond, 5*time.Second), parityAuth(t, srv.URL, "sk-edit"), nil, nil)
			if _, imgErr := runner.Run(t.Context(), GenerateSpec{
				Channel:    ChannelCheapRouter,
				Model:      "gpt-image-2",
				Prompt:     "make the sky golden",
				Size:       "1024x1024",
				Count:      1,
				References: refs,
			}, RunOptions{}); imgErr != nil {
				t.Fatalf("edit failed: %v", imgErr)
			}
			if imageParts != tc.wantImage || bracketParts != tc.wantBracket {
				t.Fatalf("image parts = %d, image[] parts = %d", imageParts, bracketParts)
			}
			if formModel != "gpt-image-2" || formPrompt != "make the sky golden" || formSize != "1024x1024" || formN != "1" {
				t.Fatalf("form fields = model=%q prompt=%q size=%q n=%q", formModel, formPrompt, formSize, formN)
			}
		})
	}
}

// The web canvas polls as soon as the task is accepted (startPolling runs a
// tick immediately) and only then waits POLL_INTERVAL_MS.
func TestPollStartsImmediatelyAfterSubmit(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations/async":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"task_id":"imgtask_now"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/images/tasks/imgtask_now":
			polls.Add(1)
			_, _ = w.Write([]byte(`{"status":"completed","result":{"data":[{"b64_json":"YQ=="}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// A two-second interval that is never waited for proves the first poll is
	// immediate rather than ticker-delayed.
	runner := NewRunner(newTestClient(2*time.Second, 5*time.Second), parityAuth(t, srv.URL, "sk-now"), nil, nil)
	started := time.Now()
	if _, imgErr := runner.Run(t.Context(), GenerateSpec{Channel: ChannelCheapRouter, Model: "gpt-image-2", Prompt: "x", Count: 1}, RunOptions{}); imgErr != nil {
		t.Fatalf("run failed: %v", imgErr)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("first poll waited %s, want an immediate poll", elapsed)
	}
	if polls.Load() != 1 {
		t.Fatalf("polls = %d, want 1", polls.Load())
	}
}

// Web-canvas poll classification: a failed task is terminal and carries the
// upstream message; auth answers settle the run; a missing task is lost.
func TestPollClassifiesTaskOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		wantKind   ErrorKind
		wantStatus int
		wantEnded  bool
		wantText   []string
	}{
		{
			name:       "failed task reports the upstream message",
			status:     http.StatusOK,
			body:       `{"status":"failed","http_status":400,"error":{"message":"content policy violation"}}`,
			wantKind:   ErrContentPolicy,
			wantStatus: 400,
			wantEnded:  true,
			wantText:   []string{"content policy violation"},
		},
		{
			name:       "unauthorized key settles the run",
			status:     http.StatusUnauthorized,
			body:       `{"error":{"type":"authentication_error","message":"invalid api key"}}`,
			wantKind:   ErrUnauthorized,
			wantStatus: 401,
			wantText:   []string{"HTTP 401", "auth: bearer"},
		},
		{
			name:       "gone task is lost",
			status:     http.StatusGone,
			body:       `{"error":{"message":"image task expired"}}`,
			wantKind:   ErrTaskLost,
			wantStatus: 410,
			wantText:   []string{"no longer available"},
		},
		{
			name:       "missing task is lost",
			status:     http.StatusNotFound,
			body:       `{"error":{"message":"image task not found"}}`,
			wantKind:   ErrTaskLost,
			wantStatus: 404,
			wantText:   []string{"no longer available"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations/async":
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"task_id":"imgtask_outcome"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/images/tasks/imgtask_outcome":
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			runner := NewRunner(newTestClient(5*time.Millisecond, 5*time.Second), parityAuth(t, srv.URL, "sk-outcome"), nil, nil)
			res, imgErr := runner.Run(t.Context(), GenerateSpec{Channel: ChannelCheapRouter, Model: "gpt-image-2", Prompt: "x", Count: 1}, RunOptions{})
			if imgErr == nil || imgErr.Kind != tc.wantKind {
				t.Fatalf("error = %+v, want kind %q", imgErr, tc.wantKind)
			}
			if imgErr.Status != tc.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", imgErr.Status, tc.wantStatus, imgErr.Message)
			}
			if imgErr.TaskEnded != tc.wantEnded {
				t.Fatalf("TaskEnded = %v, want %v", imgErr.TaskEnded, tc.wantEnded)
			}
			if imgErr.TaskID != "imgtask_outcome" || res.TaskID != "imgtask_outcome" {
				t.Fatalf("task id = %q / %q", imgErr.TaskID, res.TaskID)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(imgErr.Message, want) {
					t.Errorf("message %q does not contain %q", imgErr.Message, want)
				}
			}
		})
	}
}

// Three transient poll failures in a row pause the run, exactly like the web
// canvas: the accepted (paid) task is never reported as failed and stays
// resumable, and the message names the breakpoint.
func TestPollPausesAfterThreeTransientFailures(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations/async":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"task_id":"imgtask_flaky"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/images/tasks/imgtask_flaky":
			polls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream gateway is unavailable"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	runner := NewRunner(newTestClient(5*time.Millisecond, 10*time.Second), parityAuth(t, srv.URL, "sk-flaky"), nil, nil)
	res, imgErr := runner.Run(t.Context(), GenerateSpec{Channel: ChannelCheapRouter, Model: "gpt-image-2", Prompt: "x", Count: 1}, RunOptions{})
	if imgErr == nil || imgErr.Kind != ErrInterrupted {
		t.Fatalf("error = %+v, want interrupted (paused)", imgErr)
	}
	if imgErr.TaskEnded {
		t.Fatal("a paused run must stay resumable")
	}
	if polls.Load() != int32(pollTransientRetries) {
		t.Fatalf("polls = %d, want %d", polls.Load(), pollTransientRetries)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, want := range []string{host, "HTTP 502", "auth: bearer", "failed 3 times"} {
		if !strings.Contains(imgErr.Message, want) {
			t.Errorf("message %q does not contain %q", imgErr.Message, want)
		}
	}
	job := Job{Status: JobFailed, TaskID: res.TaskID, Error: imgErr}
	if res.TaskID != "imgtask_flaky" || !job.CanResume() {
		t.Fatalf("paused job is not resumable: task=%q error=%+v", res.TaskID, imgErr)
	}
}

func TestPollHonoursTaskDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations/async":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"task_id":"imgtask_slow"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/images/tasks/imgtask_slow":
			_, _ = w.Write([]byte(`{"status":"processing"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	runner := NewRunner(newTestClient(10*time.Millisecond, 80*time.Millisecond), parityAuth(t, srv.URL, "sk-slow"), nil, nil)
	_, imgErr := runner.Run(t.Context(), GenerateSpec{Channel: ChannelCheapRouter, Model: "gpt-image-2", Prompt: "x", Count: 1}, RunOptions{})
	if imgErr == nil || imgErr.Kind != ErrTimeout || imgErr.TaskID != "imgtask_slow" || imgErr.TaskEnded {
		t.Fatalf("error = %+v, want a resumable timeout", imgErr)
	}
}

// A submit that never reaches the gateway names the breakpoint (method, path,
// host, auth state) instead of a bare "network failure".
func TestSubmitNetworkFailureNamesBreakpoint(t *testing.T) {
	offline := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	origin := offline.URL
	offline.Close()

	client := newTestClient(5*time.Millisecond, time.Second)
	_, _, imgErr := client.GenerateCheapRouter(t.Context(), origin, "sk-network", GenerateSpec{Model: "gpt-image-2", Prompt: "x", Count: 1}, true, nil)
	if imgErr == nil || imgErr.Kind != ErrNetwork {
		t.Fatalf("error = %+v, want a network error", imgErr)
	}
	for _, want := range []string{strings.TrimPrefix(origin, "http://"), "/v1/images/generations/async", "auth: bearer"} {
		if !strings.Contains(imgErr.Message, want) {
			t.Errorf("message %q does not contain %q", imgErr.Message, want)
		}
	}
}

// A rejected submit names the HTTP status, the host and whether a credential
// was attached, so a 403 is never mistaken for a connectivity problem.
func TestSubmitHTTPFailureNamesStatusAndAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"type":"permission_error","message":"image generation is not enabled for this group"}}`))
	}))
	defer srv.Close()

	client := newTestClient(5*time.Millisecond, time.Second)
	_, _, imgErr := client.GenerateCheapRouter(t.Context(), srv.URL, "sk-denied", GenerateSpec{Model: "gpt-image-2", Prompt: "x", Count: 1}, true, nil)
	if imgErr == nil || imgErr.Status != http.StatusForbidden {
		t.Fatalf("error = %+v", imgErr)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, want := range []string{host, "HTTP 403", "auth: bearer", "not enabled"} {
		if !strings.Contains(imgErr.Message, want) {
			t.Errorf("message %q does not contain %q", imgErr.Message, want)
		}
	}
}

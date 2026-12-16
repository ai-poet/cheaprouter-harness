package live

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
	imagestudioui "github.com/ai-poet/cheaprouter-harness/internal/desktop/imagestudio"
	core "github.com/ai-poet/cheaprouter-harness/internal/imagestudio"
)

func TestImageStudioCancelAndResume(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("HOME", profile)
	t.Setenv("USERPROFILE", profile)
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	var polls, contentHits atomic.Int32
	var recordURLHit atomic.Bool
	var headerMu sync.Mutex
	var contentAuth, contentAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v1/keys":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"key":"group-key","group_id":4,"status":"active"}]}}`)
		case "GET /v1/images/tasks/accepted":
			// ResumeCheapRouterTask pauses with ErrInterrupted after 3 consecutive transient failures.
			if polls.Add(1) <= 3 {
				http.Error(w, "interrupted", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"status":"completed","result":{"data":[{"url":"/output.png"}]}}`)
		case "GET /v1/images/tasks/accepted/outputs/0/content":
			contentHits.Add(1)
			headerMu.Lock()
			contentAuth = req.Header.Get("Authorization")
			contentAccept = req.Header.Get("Accept")
			headerMu.Unlock()
			w.Header().Set("Content-Type", "image/png")
			w.Write(picture.Bytes())
		case "GET /output.png":
			recordURLHit.Store(true)
			t.Error("task output fell back to record URL instead of gateway content endpoint")
			http.NotFound(w, req)
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	auth, err := cheapauth.NewService(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.Establish(t.Context(), cheapauth.Credentials{
		Endpoint: server.URL, AccessToken: "session", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	client := core.NewClient().WithTimings(time.Millisecond, time.Second)
	s := imagestudioui.NewState()
	s.Jobs = []core.Job{{
		ID: "original", TaskID: "accepted", GroupID: 4, Stem: "image", Folder: "output", Status: core.JobRunning,
		Spec: core.GenerateSpec{Channel: core.ChannelCheapRouter, Model: "gpt-image-2", ReferencePaths: []string{"missing.png"}},
	}}
	r := &Runtime{ctx: t.Context(), imageStudio: &imageStudioRuntime{
		profileDir: profile, state: s, client: client, runner: core.NewRunner(client, auth, nil, nil),
		running: map[string]*imageStudioAttempt{},
	}}
	drain := settingsQueueTester(r)
	job := &s.Jobs[0]
	r.startImageJob(*job)
	// The initial attempt pauses after 3 consecutive transient poll failures; its callback is queued but has not reached the UI yet.
	r.workers.Wait()
	if got := polls.Load(); got != 3 {
		t.Fatalf("initial interrupted attempt polls = %d, want 3", got)
	}
	r.cancelImageStudioJob(job.ID)
	if job.TaskID != "accepted" || !job.CanResume() {
		t.Fatalf("cancelled job = %+v", job)
	}
	r.resumeImageStudioJob(job.ID)
	r.resumeImageStudioJob(job.ID)
	if job.Status != core.JobRunning || job.Error != nil || job.FinishedAt != 0 {
		t.Fatalf("resumed job = %+v", job)
	}
	drain(r)
	drain(r)
	headerMu.Lock()
	gotAuth, gotAccept := contentAuth, contentAccept
	headerMu.Unlock()
	if len(s.Jobs) != 1 || polls.Load() != 4 || contentHits.Load() != 1 || recordURLHit.Load() ||
		gotAuth != "Bearer group-key" || gotAccept != "image/*" || job.Status != core.JobDone || len(job.Outputs) != 1 {
		t.Fatalf("job = %+v, polls = %d, contentHits = %d, recordURLHit = %v, auth = %q, accept = %q",
			job, polls.Load(), contentHits.Load(), recordURLHit.Load(), gotAuth, gotAccept)
	}
	r.resumeImageStudioJob(job.ID)
	r.workers.Wait()
	if len(s.Jobs) != 1 || polls.Load() != 4 {
		t.Fatalf("completed job resumed again: jobs = %d, polls = %d", len(s.Jobs), polls.Load())
	}
	path := job.Outputs[0]
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, picture.Bytes()) || s.Thumbs[path].Status != imagestudioui.ThumbReady {
		t.Fatalf("saved bytes = %d, error = %v, thumbnail = %v", len(got), err, s.Thumbs[path].Status)
	}
}

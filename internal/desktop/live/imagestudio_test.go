package live

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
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
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v1/keys":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"key":"group-key","group_id":4,"status":"active"}]}}`)
		case "GET /v1/images/tasks/accepted":
			if polls.Add(1) == 1 {
				http.Error(w, "interrupted", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"status":"completed","result":{"data":[{"url":"/output.png"}]}}`)
		case "GET /output.png":
			if req.Header.Get("Authorization") != "" {
				t.Error("download sent a credential")
			}
			w.Write(picture.Bytes())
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
	// The earlier poll's failure is queued but has not reached the UI yet.
	r.workers.Wait()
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
	if len(s.Jobs) != 1 || polls.Load() != 2 || job.Status != core.JobDone || len(job.Outputs) != 1 {
		t.Fatalf("job = %+v, polls = %d", job, polls.Load())
	}
	path := job.Outputs[0]
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, picture.Bytes()) || s.Thumbs[path].Status != imagestudioui.ThumbReady {
		t.Fatalf("saved bytes = %d, error = %v, thumbnail = %v", len(got), err, s.Thumbs[path].Status)
	}
}

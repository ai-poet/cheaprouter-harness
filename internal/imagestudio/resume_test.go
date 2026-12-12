package imagestudio

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
)

func TestResumeTaskOnlyReadsOriginalRoute(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			t.Errorf("unexpected write: %s %s", req.Method, req.URL.Path)
			http.Error(w, "unexpected write", http.StatusMethodNotAllowed)
			return
		}
		switch req.URL.Path {
		case "/api/v1/keys":
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"key":"default"},{"group_id":7,"key":"route-7","status":"active"}]}}`)
		case "/v1/images/tasks/accepted":
			if req.Header.Get("Authorization") != "Bearer route-7" {
				t.Error("poll did not use the original group")
			}
			if polls.Add(1) == 1 {
				fmt.Fprint(w, `{"status":"processing"}`)
				return
			}
			fmt.Fprint(w, `{"status":"completed","result":{"data":[{"url":"/files/image.png"}]}}`)
		default:
			t.Errorf("unexpected read: %s", req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	auth, err := cheapauth.NewService(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.Establish(t.Context(), cheapauth.Credentials{
		Endpoint: srv.URL, AccessToken: "session", RefreshToken: "refresh", ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(newTestClient(time.Millisecond, time.Second), auth, nil, nil)
	result, imgErr := runner.ResumeTask(t.Context(), "accepted", "gpt-image-2", 7)
	if imgErr != nil || result.Channel != ChannelCheapRouter || result.GroupID != 7 || result.TaskID != "accepted" ||
		result.Origin != srv.URL || result.Endpoint != DisplayHost(srv.URL) || result.Model != "gpt-image-2" ||
		len(result.Outputs) != 1 || result.Outputs[0].Source.URL != "/files/image.png" {
		t.Fatalf("resume = %+v, error = %v", result, imgErr)
	}
	_, imgErr = runner.ResumeTask(t.Context(), "accepted", "gpt-image-2", 8)
	if imgErr == nil || imgErr.Kind != ErrUnauthorized || imgErr.TaskID != "accepted" || polls.Load() != 2 {
		t.Fatalf("missing key: error = %+v, polls = %d", imgErr, polls.Load())
	}
}

func TestCustomImageOriginAndResume(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprint(w, `{"data":[{"url":"files/image.png"}]}`)
	}))
	defer srv.Close()
	runner := NewRunner(nil, nil, nil, nil)
	result, err := runner.Run(t.Context(), GenerateSpec{Channel: ChannelCustom}, RunOptions{
		CustomConfig: &CustomConfig{BaseURL: srv.URL + "/v1/", Model: "custom"},
	})
	if err != nil || result.Origin != srv.URL+"/v1" {
		t.Fatalf("custom result = %+v, error = %v", result, err)
	}
	_, err = runner.ResumeTask(t.Context(), "custom-task", "custom", 0)
	if err == nil || err.Kind != ErrBadRequest || err.Message != "custom image API tasks cannot be resumed" {
		t.Fatalf("custom resume = %v", err)
	}
}

func TestJobCanResumeAfterReload(t *testing.T) {
	store, err := NewIndexStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	jobs := []Job{
		{Status: JobCancelled, TaskID: "cancelled"},
		{Status: JobFailed, TaskID: "timeout", Error: &ImageError{Kind: ErrTimeout}},
		{Status: JobRunning, TaskID: "interrupted"},
		{Status: JobFailed, TaskID: "ended", Error: &ImageError{Kind: ErrOther, TaskEnded: true}},
		{Status: JobCancelled},
		{Status: JobDone, TaskID: "done"},
		{Status: JobCancelled, TaskID: "custom", Spec: GenerateSpec{Channel: ChannelCustom}},
	}
	if jobs[2].CanResume() {
		t.Fatal("running job is already polling")
	}
	if err := store.Save(Index{Jobs: jobs}); err != nil {
		t.Fatal(err)
	}
	idx, err := store.Load(time.Now())
	if err != nil || len(idx.Jobs) != len(jobs) {
		t.Fatalf("load = %+v, error = %v", idx, err)
	}
	for i, job := range idx.Jobs {
		if job.CanResume() != (i < 3) {
			t.Errorf("unexpected resume eligibility: %+v", job)
		}
	}
}

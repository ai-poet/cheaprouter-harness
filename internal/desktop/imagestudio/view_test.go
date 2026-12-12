package imagestudio

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	core "github.com/ai-poet/cheaprouter-harness/internal/imagestudio"
	"github.com/egoist/mygo/ui"
)

func TestStudioOperationControl(t *testing.T) {
	for _, lang := range []string{"en", "zh-CN"} {
		t.Run(lang, func(t *testing.T) {
			s := readyState("gpt-image-2")
			s.Prompt = "test"
			s.AddReferencePaths(refPaths(1))
			tt := ui.NewTester(func(c *ui.Context) { Page(c, s) }, 960, 720)
			tt.SetLocale(lang)
			tt.SetDark(lang == "zh-CN")
			if !tt.HasText(i18n.In(lang, "image_studio_operation_edit_hint")) {
				t.Fatalf("missing edit hint: %q", tt.Texts())
			}
			generate := i18n.In(lang, "image_studio_generate")
			if err := tt.Click(generate); err != nil {
				t.Fatal(err)
			}
			if s.Operation != OperationGenerate || !tt.HasText(i18n.In(lang, "image_studio_generate_needs_no_references")) {
				t.Fatalf("missing reference warning: %q", tt.Texts())
			}
			if button, ok := tt.AccessByRole(ui.RoleButton, generate); !ok || !button.Disabled {
				t.Fatalf("generate button = %+v, found = %v", button, ok)
			}
		})
	}
}

func TestStudioTaskCards(t *testing.T) {
	s := readyState("gpt-image-2")
	s.Jobs = []core.Job{{ID: "job", Status: core.JobRunning, GroupName: "group"}}
	job := &s.Jobs[0]
	s.CancelJob = func(string) {}
	var resumed string
	s.ResumeJob = func(id string) { resumed = id }
	tt := ui.NewTester(func(c *ui.Context) { Page(c, s) }, 960, 720)
	tt.SetLocale("en")
	has := func(key string, want bool) {
		t.Helper()
		if tt.HasText(i18n.In("en", key)) != want {
			t.Fatalf("%s visibility should be %v: %q", key, want, tt.Texts())
		}
	}
	has("image_studio_running_direct", true)
	cancelCount := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == i18n.In("en", "image_studio_cancel") {
			cancelCount++
		}
	}
	if cancelCount != 1 {
		t.Fatalf("cancel buttons = %d", cancelCount)
	}
	job.TaskID = "accepted"
	tt.Frame()
	has("image_studio_running_task", true)
	job.Status = core.JobFailed
	job.Error = &core.ImageError{Kind: core.ErrNetwork, Message: "raw failure"}
	tt.Frame()
	has("image_studio_error_network", true)
	has("image_studio_resume", true)
	if tt.HasText(job.Error.Message) {
		t.Fatal("raw network failure visible")
	}
	job.Error.Kind, job.Error.TaskEnded = core.ErrOther, true
	tt.Frame()
	has("image_studio_resume", false)
	detail := i18n.In("en", "image_studio_error_detail", "message", job.Error.Message)
	if !tt.HasText(detail) {
		t.Fatalf("missing error detail: %q", tt.Texts())
	}
	job.Status, job.Error.TaskEnded = core.JobCancelled, false
	tt.Frame()
	has("image_studio_error_cancelled", true)
	if tt.HasText(detail) {
		t.Fatal("cancelled job exposes a raw error")
	}
	if err := tt.Click(i18n.In("en", "image_studio_resume")); err != nil || resumed != job.ID {
		t.Fatalf("resume callback = %q, error = %v", resumed, err)
	}
}

func TestStudioOutputMenu(t *testing.T) {
	s := readyState("gpt-image-2")
	s.Jobs = []core.Job{{ID: "done", Status: core.JobDone, Outputs: []string{"out.png"}}}
	noOp := func(string) {}
	s.SaveImageAs, s.RevealImage, s.UseAsReference, s.Inpaint = noOp, noOp, noOp, noOp
	s.RetryJob, s.RemoveJob = noOp, noOp
	var copied string
	s.CopyImage = func(path string) { copied = path }
	tt := ui.NewTester(func(c *ui.Context) { Page(c, s) }, 1120, 900)
	tt.SetLocale("en")
	if err := tt.Click(i18n.In("en", "more")); err != nil {
		t.Fatal(err)
	}
	var lastY float32
	for _, key := range []string{
		"image_studio_save_as", "image_studio_reveal", "image_studio_copy_image",
		"image_studio_use_reference", "image_studio_inpaint", "image_studio_copy_prompt",
		"image_studio_apply_params", "image_studio_rerun", "image_studio_remove",
	} {
		item, ok := tt.AccessByRole(ui.RoleMenuItem, i18n.In("en", key))
		if !ok || item.Bounds.Y <= lastY {
			t.Fatalf("missing or misplaced menu item %s: %q", key, tt.Texts())
		}
		lastY = item.Bounds.Y
	}
	if err := tt.Click(i18n.In("en", "image_studio_copy_image")); err != nil || copied != "out.png" {
		t.Fatalf("copied path = %q, error = %v", copied, err)
	}
}

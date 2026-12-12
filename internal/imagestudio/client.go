package imagestudio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ai-poet/cheaprouter-harness/internal/cheapauth"
	"github.com/egoist/mygo/netproxy"
)

const (
	maxSyncBodyBytes = 64 << 20

	// pollRequestTimeout bounds one task poll, matching the web canvas's 15s
	// per-poll request cap so a stalled gateway cannot pin a poll in flight.
	pollRequestTimeout = 15 * time.Second
	// pollTransientRetries is how many consecutive transient poll failures the
	// web canvas tolerates before it pauses the run for a manual resume.
	pollTransientRetries = 3
	// pollBackoffMax caps the exponential backoff between failed polls.
	pollBackoffMax = 30 * time.Second
	// outputFetchTimeout bounds one output download, like the web canvas.
	outputFetchTimeout = 60 * time.Second
)

// Client performs background HTTP image generation, editing, and output downloads.
// All methods honor ctx cancellation and redact secrets from errors.
type Client struct {
	httpClient     *http.Client
	downloadClient *http.Client
	pollInterval   time.Duration
	taskTimeout    time.Duration
}

// NewClient constructs an image generation client with sane timeouts.
func NewClient() *Client {
	transport := netproxy.Transport()
	return &Client{
		httpClient:     &http.Client{Transport: transport, Timeout: 16 * time.Minute},
		downloadClient: &http.Client{Transport: transport, Timeout: 5 * time.Minute},
		pollInterval:   PollInterval,
		taskTimeout:    TaskTimeout + 2*time.Minute,
	}
}

// WithTimings returns a shallow copy of Client using custom async poll interval
// and task timeout durations when positive.
func (c *Client) WithTimings(pollInterval, taskTimeout time.Duration) *Client {
	copy := *c
	if pollInterval > 0 {
		copy.pollInterval = pollInterval
	}
	if taskTimeout > 0 {
		copy.taskTimeout = taskTimeout
	}
	return &copy
}

func (c *Client) effectivePollInterval() time.Duration {
	if c.pollInterval > 0 {
		return c.pollInterval
	}
	return PollInterval
}

func (c *Client) effectiveTaskTimeout() time.Duration {
	if c.taskTimeout > 0 {
		return c.taskTimeout
	}
	return TaskTimeout + 2*time.Minute
}

// GenerateCheapRouter calls CheapRouter's Images API (generations or edits when
// spec.References is non-empty). It attempts async task submission + polling
// when tryAsync is true and falls back to synchronous generation (SSE stream
// for OpenAI image models, JSON for Grok/others) when async tasks are unavailable.
func (c *Client) GenerateCheapRouter(
	ctx context.Context,
	origin, apiKey string,
	spec GenerateSpec,
	tryAsync bool,
	onTaskID func(string),
) ([]ImageOutput, bool, *ImageError) {
	if spec.IsEdit() {
		if err := validateEdit(spec); err != nil {
			return nil, !tryAsync, err
		}
	}
	asyncDisabled := !tryAsync
	if tryAsync {
		taskID, err := c.submitCheapRouterAsync(ctx, origin, apiKey, spec)
		if err == nil {
			if onTaskID != nil {
				onTaskID(taskID)
			}
			outputs, pollErr := c.ResumeCheapRouterTask(ctx, origin, apiKey, taskID)
			return outputs, false, pollErr
		}
		if err.Kind == ErrCancelled {
			return nil, false, err
		}
		if err.Kind == ErrAsyncUnavailable {
			asyncDisabled = true
		} else if err.Kind != ErrWrongPlatform {
			return nil, false, err
		}
	}
	outputs, err := c.generateCheapRouterSync(ctx, origin, apiKey, spec)
	return outputs, asyncDisabled, err
}

// GenerateCustom calls a user-configured OpenAI Images-compatible endpoint
// (POST /v1/images/generations or POST /v1/images/edits when spec.References is
// non-empty), supporting both b64_json and url responses.
func (c *Client) GenerateCustom(ctx context.Context, cfg CustomConfig, spec GenerateSpec) ([]ImageOutput, *ImageError) {
	model := strings.TrimSpace(spec.Model)
	if model == "" {
		model = strings.TrimSpace(cfg.Model)
	}
	if model == "" {
		return nil, &ImageError{Kind: ErrBadRequest, Message: "model is required"}
	}
	spec.Model = model
	extra, extraErr := ParseExtraParams(cfg.ExtraParams)
	if extraErr != nil {
		if ie, ok := extraErr.(*ImageError); ok {
			return nil, ie
		}
		return nil, &ImageError{Kind: ErrBadRequest, Message: "invalid extra parameters"}
	}
	if spec.IsEdit() {
		endpoint, err := EditsURL(cfg.BaseURL)
		if err != nil {
			if ie, ok := err.(*ImageError); ok {
				return nil, ie
			}
			return nil, &ImageError{Kind: ErrBadRequest, Message: "invalid base URL"}
		}
		outputs, editErr := c.GenerateEdits(ctx, endpoint, cfg.APIKey, spec, extra)
		if editErr != nil && (editErr.Status == http.StatusNotFound || editErr.Status == http.StatusMethodNotAllowed || editErr.Status == http.StatusNotImplemented) {
			return nil, &ImageError{
				Kind:    ErrBadRequest,
				Status:  editErr.Status,
				Message: fmt.Sprintf("custom image API does not support image editing (/v1/images/edits, HTTP %d): %s", editErr.Status, editErr.Message),
			}
		}
		return outputs, editErr
	}
	endpoint, err := GenerationsURL(cfg.BaseURL)
	if err != nil {
		if ie, ok := err.(*ImageError); ok {
			return nil, ie
		}
		return nil, &ImageError{Kind: ErrBadRequest, Message: "invalid base URL"}
	}
	payload := buildJSONPayload(model, spec.Prompt, spec.Size, spec.Quality, spec.ResponseFormat, spec.NormalizedCount(), false, false, extra)
	body, status, reqErr := c.postJSON(ctx, endpoint, cfg.APIKey, payload, 10*time.Minute)
	if reqErr != nil {
		return nil, reqErr
	}
	if status < 200 || status >= 300 {
		return nil, statusError(status, body, cfg.APIKey, http.MethodPost, endpoint, requestAuthed(cfg.APIKey))
	}
	outputs, parseErr := ParseOutputs(body, cfg.APIKey)
	if parseErr != nil {
		return nil, parseErr
	}
	return outputs, nil
}

// GenerateEdits sends a multipart/form-data request to an OpenAI-compatible
// POST /v1/images/edits endpoint with one or more reference images ("image"
// parts), supporting both b64_json and url responses.
func (c *Client) GenerateEdits(
	ctx context.Context,
	endpoint, apiKey string,
	spec GenerateSpec,
	extra map[string]any,
) ([]ImageOutput, *ImageError) {
	if err := validateEdit(spec); err != nil {
		return nil, err
	}
	if strings.TrimSpace(spec.Model) == "" {
		return nil, &ImageError{Kind: ErrBadRequest, Message: "model is required"}
	}
	grok := cheapauth.IsGrokImageModel(spec.Model)
	payload, contentType, err := buildMultipartPayload(spec, spec.NormalizedCount(), false, grok, extra, "image", true)
	if err != nil {
		return nil, err
	}
	body, status, reqErr := c.postMultipart(ctx, endpoint, apiKey, contentType, payload, 10*time.Minute)
	if reqErr != nil {
		return nil, reqErr
	}
	if status < 200 || status >= 300 {
		return nil, statusError(status, body, apiKey, http.MethodPost, endpoint, requestAuthed(apiKey))
	}
	return ParseOutputs(body, apiKey)
}

func validateReferences(refs []ReferenceImage) *ImageError {
	if len(refs) == 0 {
		return &ImageError{Kind: ErrBadRequest, Message: "at least one reference image is required for editing"}
	}
	for i, ref := range refs {
		if len(ref.Data) == 0 {
			return &ImageError{Kind: ErrBadRequest, Message: fmt.Sprintf("reference image %d is empty", i+1)}
		}
		if len(ref.Data) > MaxReferenceBytes {
			return &ImageError{Kind: ErrBadRequest, Message: fmt.Sprintf("reference image %d exceeds the 20 MiB upload limit", i+1)}
		}
	}
	return nil
}

func validateEdit(spec GenerateSpec) *ImageError {
	if err := validateReferences(spec.References); err != nil {
		return err
	}
	if spec.Mask != nil && len(spec.Mask.Data) == 0 {
		return &ImageError{Kind: ErrBadRequest, Message: "mask image is empty"}
	}
	return nil
}

func (c *Client) submitCheapRouterAsync(ctx context.Context, origin, apiKey string, spec GenerateSpec) (string, *ImageError) {
	relPath := "images/generations/async"
	if spec.IsEdit() {
		relPath = "images/edits/async"
	}
	endpoint, err := CheapRouterImageURL(origin, relPath)
	if err != nil {
		return "", &ImageError{Kind: ErrBadRequest, Message: "invalid gateway endpoint"}
	}
	grok := cheapauth.IsGrokImageModel(spec.Model)
	var (
		body   []byte
		status int
		reqErr *ImageError
	)
	if spec.IsEdit() {
		// The web canvas names one source image "image" and several "image[]";
		// the gateway parser accepts both but only the web shape is proven.
		imageField := "image[]"
		if len(spec.References) == 1 {
			imageField = "image"
		}
		payload, contentType, buildErr := buildMultipartPayload(spec, spec.NormalizedCount(), false, grok, nil, imageField, false)
		if buildErr != nil {
			return "", buildErr
		}
		body, status, reqErr = c.postMultipart(ctx, endpoint, apiKey, contentType, payload, 3*time.Minute)
	} else {
		body, status, reqErr = c.postJSON(ctx, endpoint, apiKey, buildAsyncJSONPayload(spec), 3*time.Minute)
	}
	if reqErr != nil {
		return "", reqErr
	}
	if status < 200 || status >= 300 {
		return "", statusError(status, body, apiKey, http.MethodPost, endpoint, requestAuthed(apiKey))
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return "", statusError(status, body, apiKey, http.MethodPost, endpoint, requestAuthed(apiKey))
	}
	if rawErr, exists := obj["error"]; exists && rawErr != nil {
		return "", statusError(status, body, apiKey, http.MethodPost, endpoint, requestAuthed(apiKey))
	}
	for _, field := range []string{"id", "task_id"} {
		if v, ok := obj[field].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), nil
		}
	}
	return "", &ImageError{Kind: ErrOther, Message: "gateway returned no task id"}
}

// ResumeCheapRouterTask polls an existing task without submitting a new
// request. It follows the web canvas exactly: the task is polled immediately,
// then once per PollInterval; a transient failure (network, 5xx, 429, a poll
// that overran pollRequestTimeout) backs off exponentially without ever
// resubmitting, and three consecutive failures pause the run (ErrInterrupted)
// instead of reporting an accepted, paid task as failed. Auth answers settle
// the run, and a missing or gone task is reported as ErrTaskLost.
func (c *Client) ResumeCheapRouterTask(ctx context.Context, origin, apiKey, taskID string) ([]ImageOutput, *ImageError) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, &ImageError{Kind: ErrBadRequest, Message: "image task id is required"}
	}
	endpoint, err := CheapRouterImageURL(origin, "images/tasks/"+url.PathEscape(taskID))
	if err != nil {
		return nil, &ImageError{Kind: ErrBadRequest, Message: "invalid task endpoint", TaskID: taskID}
	}
	withTask := func(ie *ImageError) *ImageError {
		if ie != nil && ie.TaskID == "" {
			ie.TaskID = taskID
		}
		return ie
	}
	timeout := c.effectiveTaskTimeout()
	deadline := time.Now().Add(timeout)
	interval := c.effectivePollInterval()
	failures := 0

	for poll := 0; ; poll++ {
		if poll > 0 {
			if ctxErr := waitPoll(ctx, deadline, pollDelay(interval, failures)); ctxErr != nil {
				return nil, withTask(ctxErr)
			}
		}
		if ctxErr := contextPollError(ctx); ctxErr != nil {
			return nil, withTask(ctxErr)
		}
		if time.Now().After(deadline) {
			return nil, withTask(&ImageError{Kind: ErrTimeout, Message: fmt.Sprintf("image task %s on %s timed out after %s", taskID, DisplayHost(endpoint), timeout)})
		}

		body, status, reqErr := c.getJSON(ctx, endpoint, apiKey, pollRequestTimeout)
		if reqErr != nil {
			if reqErr.Kind == ErrCancelled {
				return nil, withTask(reqErr)
			}
			failures++
			if failures >= pollTransientRetries {
				return nil, withTask(pollPausedError(taskID, endpoint, failures, reqErr))
			}
			continue
		}
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return nil, withTask(statusError(status, body, apiKey, http.MethodGet, endpoint, requestAuthed(apiKey)))
		case status == http.StatusGone || status == http.StatusNotFound:
			lost := statusError(status, body, apiKey, http.MethodGet, endpoint, requestAuthed(apiKey))
			lost.Kind = ErrTaskLost
			lost.Message = fmt.Sprintf("image task %s is no longer available on %s: %s", taskID, DisplayHost(endpoint), lost.Message)
			return nil, withTask(lost)
		case status < 200 || status >= 300:
			ie := statusError(status, body, apiKey, http.MethodGet, endpoint, requestAuthed(apiKey))
			failures++
			if failures >= pollTransientRetries {
				return nil, withTask(pollPausedError(taskID, endpoint, failures, ie))
			}
			continue
		}

		failures = 0
		done, outputs, taskErr := parseTaskResponse(body, apiKey)
		if taskErr != nil {
			return nil, withTask(taskErr)
		}
		if done {
			return outputs, nil
		}
	}
}

// pollDelay is the wait after failures consecutive failed polls: the base
// interval doubled per failure, capped like the web canvas.
func pollDelay(interval time.Duration, failures int) time.Duration {
	delay := interval
	for i := 0; i < failures && delay < pollBackoffMax; i++ {
		delay *= 2
	}
	if delay > pollBackoffMax {
		delay = pollBackoffMax
	}
	return delay
}

// waitPoll sleeps before the next poll, honouring cancellation and the task
// deadline so a long backoff can neither outlive the run nor block a cancel.
func waitPoll(ctx context.Context, deadline time.Time, delay time.Duration) *ImageError {
	wake := time.Now().Add(delay)
	if wake.After(deadline) {
		wake = deadline
	}
	timer := time.NewTimer(time.Until(wake))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return contextPollError(ctx)
	case <-timer.C:
	}
	if time.Now().After(deadline) {
		return &ImageError{Kind: ErrTimeout, Message: "image task timed out"}
	}
	return nil
}

// contextPollError converts a finished context into the matching error kind.
func contextPollError(ctx context.Context) *ImageError {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &ImageError{Kind: ErrTimeout, Message: "image task timed out"}
	case errors.Is(ctx.Err(), context.Canceled):
		return &ImageError{Kind: ErrCancelled, Message: "cancelled"}
	default:
		return nil
	}
}

// pollPausedError reports that polling stopped for now: the task was accepted
// and may still be running, so the error stays resumable (TaskEnded is false).
func pollPausedError(taskID, endpoint string, failures int, last *ImageError) *ImageError {
	detail := "no response"
	if last != nil && strings.TrimSpace(last.Message) != "" {
		detail = last.Message
	}
	return &ImageError{
		Kind:    ErrInterrupted,
		Message: fmt.Sprintf("polling image task %s on %s failed %d times in a row; the task may still be running: %s", taskID, DisplayHost(endpoint), failures, detail),
	}
}

func (c *Client) generateCheapRouterSync(ctx context.Context, origin, apiKey string, spec GenerateSpec) ([]ImageOutput, *ImageError) {
	relPath := "images/generations"
	if spec.IsEdit() {
		relPath = "images/edits"
	}
	endpoint, err := CheapRouterImageURL(origin, relPath)
	if err != nil {
		return nil, &ImageError{Kind: ErrBadRequest, Message: "invalid gateway endpoint"}
	}
	grok := cheapauth.IsGrokImageModel(spec.Model)
	count := spec.NormalizedCount()
	sendOne := func(n int, stream bool) ([]byte, int, *ImageError) {
		if spec.IsEdit() {
			payload, contentType, buildErr := buildMultipartPayload(spec, n, stream, grok, nil, "image[]", true)
			if buildErr != nil {
				return nil, 0, buildErr
			}
			return c.postMultipart(ctx, endpoint, apiKey, contentType, payload, 16*time.Minute)
		}
		payload := buildJSONPayload(spec.Model, spec.Prompt, spec.Size, spec.Quality, spec.ResponseFormat, n, stream, grok, nil)
		return c.postJSON(ctx, endpoint, apiKey, payload, 16*time.Minute)
	}
	if grok {
		body, status, reqErr := sendOne(count, false)
		if reqErr != nil {
			return nil, reqErr
		}
		if status < 200 || status >= 300 {
			return nil, statusError(status, body, apiKey, http.MethodPost, endpoint, requestAuthed(apiKey))
		}
		return ParseOutputs(body, apiKey)
	}
	var outputs []ImageOutput
	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			if len(outputs) > 0 {
				return outputs, nil
			}
			return nil, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		body, status, reqErr := sendOne(1, true)
		if reqErr != nil {
			if len(outputs) == 0 {
				return nil, reqErr
			}
			break
		}
		if status < 200 || status >= 300 {
			if len(outputs) == 0 {
				return nil, statusError(status, body, apiKey, http.MethodPost, endpoint, requestAuthed(apiKey))
			}
			break
		}
		batch, parseErr := ParseOutputs(body, apiKey)
		if parseErr != nil {
			if len(outputs) == 0 {
				return nil, parseErr
			}
			break
		}
		outputs = append(outputs, batch...)
	}
	if len(outputs) == 0 {
		return nil, &ImageError{Kind: ErrOther, Message: "gateway returned no images"}
	}
	return outputs, nil
}

// buildAsyncJSONPayload mirrors the web canvas submit body exactly: the async
// endpoint takes model/prompt/size/n and an optional quality. There is no
// stream (the gateway rejects streaming for async tasks) and no
// response_format; outputs are fetched through the gateway content endpoint.
func buildAsyncJSONPayload(spec GenerateSpec) map[string]any {
	grok := cheapauth.IsGrokImageModel(spec.Model)
	body := map[string]any{
		"model":  strings.TrimSpace(spec.Model),
		"prompt": spec.Prompt,
		"n":      spec.NormalizedCount(),
	}
	if s := strings.TrimSpace(spec.Size); s != "" && (!strings.EqualFold(s, "auto") || !grok) {
		body["size"] = s
	}
	if !grok {
		if q := strings.TrimSpace(spec.Quality); q != "" && !strings.EqualFold(q, "auto") {
			body["quality"] = q
		}
	}
	return body
}

func buildJSONPayload(model, prompt, size, quality, responseFormat string, count int, stream, grok bool, extra map[string]any) map[string]any {
	body := make(map[string]any, 8+len(extra))
	for k, v := range extra {
		body[k] = v
	}
	body["model"] = strings.TrimSpace(model)
	body["prompt"] = prompt
	if count < 1 {
		count = 1
	}
	body["n"] = count
	if s := strings.TrimSpace(size); s != "" && !strings.EqualFold(s, "auto") {
		body["size"] = s
	} else if strings.EqualFold(strings.TrimSpace(size), "auto") && !grok {
		body["size"] = "auto"
	}
	if !grok {
		if q := strings.TrimSpace(quality); q != "" && !strings.EqualFold(q, "auto") {
			body["quality"] = q
		}
	}
	if stream {
		body["stream"] = true
	} else if rf := strings.TrimSpace(responseFormat); rf != "" {
		body["response_format"] = rf
	} else if grok {
		if _, set := body["response_format"]; !set {
			body["response_format"] = "b64_json"
		}
	}
	return body
}

func buildMultipartPayload(
	spec GenerateSpec,
	count int,
	stream, grok bool,
	extra map[string]any,
	imageField string,
	includeResponseFormat bool,
) ([]byte, string, *ImageError) {
	if count < 1 {
		count = 1
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	written := map[string]bool{}
	writeField := func(name, value string) error {
		written[name] = true
		return writer.WriteField(name, value)
	}
	if err := writeField("model", strings.TrimSpace(spec.Model)); err != nil {
		return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart model"}
	}
	if err := writeField("prompt", spec.Prompt); err != nil {
		return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart prompt"}
	}
	if err := writeField("n", strconv.Itoa(count)); err != nil {
		return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart count"}
	}
	if s := strings.TrimSpace(spec.Size); s != "" && !strings.EqualFold(s, "auto") {
		if err := writeField("size", s); err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart size"}
		}
	} else if strings.EqualFold(strings.TrimSpace(spec.Size), "auto") && !grok {
		if err := writeField("size", "auto"); err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart size"}
		}
	}
	if !grok {
		if q := strings.TrimSpace(spec.Quality); q != "" && !strings.EqualFold(q, "auto") {
			if err := writeField("quality", q); err != nil {
				return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart quality"}
			}
		}
	}
	if stream {
		if err := writeField("stream", "true"); err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart stream"}
		}
	} else if rf := strings.TrimSpace(spec.ResponseFormat); rf != "" && includeResponseFormat {
		if err := writeField("response_format", rf); err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart response_format"}
		}
	} else if grok && includeResponseFormat {
		if _, set := extra["response_format"]; !set {
			if err := writeField("response_format", "b64_json"); err != nil {
				return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart response_format"}
			}
		}
	}
	for k, v := range extra {
		if written[k] || k == "image" || k == "image[]" || v == nil {
			continue
		}
		var text string
		switch val := v.(type) {
		case string:
			text = val
		case bool:
			text = strconv.FormatBool(val)
		case float64:
			text = strconv.FormatFloat(val, 'f', -1, 64)
		default:
			if encoded, err := json.Marshal(val); err == nil {
				text = string(encoded)
			}
		}
		if text != "" {
			if err := writer.WriteField(k, text); err != nil {
				return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to encode multipart extra parameter"}
			}
		}
	}
	for i, ref := range spec.References {
		ext := SniffExtension(ref.Data)
		mime := strings.TrimSpace(ref.MimeType)
		if mime == "" {
			mime = MimeTypeForExt(ext)
		}
		filename := sanitizeMultipartFilename(ref.Filename, fmt.Sprintf("reference-%d.%s", i+1, ext))
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, imageField, filename))
		header.Set("Content-Type", mime)
		part, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to create multipart image part"}
		}
		if _, err := part.Write(ref.Data); err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to write multipart image data"}
		}
	}
	if spec.Mask != nil {
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", `form-data; name="mask"; filename="mask.png"`)
		header.Set("Content-Type", "image/png")
		part, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to create multipart mask part"}
		}
		if _, err := part.Write(spec.Mask.Data); err != nil {
			return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to write multipart mask data"}
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", &ImageError{Kind: ErrBadRequest, Message: "failed to finalize multipart request"}
	}
	return buf.Bytes(), writer.FormDataContentType(), nil
}

func sanitizeMultipartFilename(raw, fallback string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	if base == "" || base == "." || base == "/" || base == `\` {
		base = fallback
	}
	var b strings.Builder
	for _, r := range base {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

func (c *Client) postMultipart(ctx context.Context, endpoint, apiKey, contentType string, payload []byte, timeout time.Duration) ([]byte, int, *ImageError) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, &ImageError{Kind: ErrBadRequest, Message: "invalid request URL"}
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return c.execute(ctx, reqCtx, req, apiKey)
}

func (c *Client) postJSON(ctx context.Context, endpoint, apiKey string, payload map[string]any, timeout time.Duration) ([]byte, int, *ImageError) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, &ImageError{Kind: ErrBadRequest, Message: "failed to encode request"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, 0, &ImageError{Kind: ErrBadRequest, Message: "invalid request URL"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return c.execute(ctx, reqCtx, req, apiKey)
}

func (c *Client) getJSON(ctx context.Context, endpoint, apiKey string, timeout time.Duration) ([]byte, int, *ImageError) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, &ImageError{Kind: ErrBadRequest, Message: "invalid request URL"}
	}
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return c.execute(ctx, reqCtx, req, apiKey)
}

func (c *Client) execute(parentCtx, reqCtx context.Context, req *http.Request, secret string) ([]byte, int, *ImageError) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(parentCtx.Err(), context.Canceled) {
			return nil, 0, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return nil, 0, &ImageError{Kind: ErrTimeout, Message: "request timed out"}
		}
		return nil, 0, networkError(req.Method, req.URL.String(), secret, requestAuthed(req.Header.Get("Authorization")), err)
	}
	defer resp.Body.Close()
	limit := int64(maxSyncBodyBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		limit = MaxErrorBodyBytes
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if readErr != nil {
		if errors.Is(parentCtx.Err(), context.Canceled) {
			return nil, 0, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return nil, 0, &ImageError{Kind: ErrTimeout, Message: "request timed out"}
		}
		ie := networkError(req.Method, req.URL.String(), secret, requestAuthed(req.Header.Get("Authorization")), readErr)
		ie.Status = resp.StatusCode
		return nil, resp.StatusCode, ie
	}
	return raw, resp.StatusCode, nil
}

// requestAuthed reports whether a credential was attached to a request; error
// messages carry it so a 401 with "auth: none" is never confused with a bad key.
func requestAuthed(key string) bool {
	return strings.TrimSpace(key) != ""
}

func authDescription(authed bool) string {
	if authed {
		return "auth: bearer"
	}
	return "auth: none"
}

// endpointPath keeps only the API path of an endpoint for error messages; the
// host is reported separately and a query may carry a signed token.
func endpointPath(endpoint string) string {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || strings.TrimSpace(parsed.Path) == "" {
		return strings.TrimSpace(endpoint)
	}
	return parsed.Path
}

// networkError names the request that never got an answer: method, path,
// host, the transport failure and whether a credential was attached.
func networkError(method, endpoint, secret string, authed bool, err error) *ImageError {
	detail := "unknown transport error"
	if err != nil {
		detail = sanitizeSecret(err.Error(), secret)
	}
	return &ImageError{
		Kind:    ErrNetwork,
		Message: fmt.Sprintf("%s %s on %s failed (%s): %s", method, endpointPath(endpoint), downloadHost(endpoint), authDescription(authed), detail),
	}
}

// statusError classifies one non-2xx response and prefixes the breakpoint:
// method, path, host, HTTP status and whether a credential was attached.
func statusError(status int, body []byte, secret, method, endpoint string, authed bool) *ImageError {
	ie := ClassifyError(status, body, secret)
	ie.Message = fmt.Sprintf("%s %s on %s returned HTTP %d (%s): %s",
		method, endpointPath(endpoint), downloadHost(endpoint), status, authDescription(authed), ie.Message)
	return ie
}

func isDataURI(raw string) bool {
	const prefix = "data:"
	return len(raw) >= len(prefix) && strings.EqualFold(raw[:len(prefix)], prefix)
}

// downloadHost 只保留 scheme+host，便于把失败位置写进错误信息而不泄露路径/签名。
func downloadHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "unknown host"
	}
	return parsed.Scheme + "://" + parsed.Host
}

// ResolveImageURL resolves gateway-relative outputs while preserving absolute
// HTTP(S) URLs and inline data URIs.
func ResolveImageURL(raw, base string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("image URL is empty")
	}
	if isDataURI(raw) {
		return raw, nil
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid image URL: %w", err)
	}
	switch ref.Scheme {
	case "http", "https":
		if ref.Hostname() == "" {
			return "", fmt.Errorf("image URL %q has no host", raw)
		}
		return raw, nil
	case "":
		// Relative references need the gateway that produced this output.
	default:
		return "", fmt.Errorf("unsupported image URL scheme %q (image URL %q)", ref.Scheme, raw)
	}

	base = strings.TrimSpace(base)
	if base == "" {
		return "", fmt.Errorf("image URL %q is relative and no gateway base URL is configured", raw)
	}
	gateway, err := url.Parse(base)
	if err != nil || (gateway.Scheme != "http" && gateway.Scheme != "https") || gateway.Hostname() == "" || gateway.User != nil {
		return "", fmt.Errorf("image URL %q is relative and requires a valid HTTP or HTTPS gateway base URL", raw)
	}
	if strings.HasPrefix(raw, "//") {
		if ref.Hostname() == "" {
			return "", fmt.Errorf("relative image URL %q has no host", raw)
		}
		return gateway.Scheme + ":" + raw, nil
	}
	return gateway.ResolveReference(ref).String(), nil
}

// OutputSource tells DecodeOutputAt and SaveOutputsAt where relative output
// URLs belong and which credential may fetch them. When TaskID is set the
// bytes come from the gateway's own task content endpoint
// (/v1/images/tasks/{id}/outputs/{index}/content) with BaseURL's key, exactly
// like the web canvas: the URL stored in the task result is never contacted,
// because it may name upstream storage the client cannot reach.
type OutputSource struct {
	BaseURL string
	APIKey  string
	TaskID  string
}

// SaveOutputs writes every ImageOutput to <outputDir>/<stem>-<idx>.<ext>.
func (c *Client) SaveOutputs(ctx context.Context, outputs []ImageOutput, outputDir, stem string) ([]string, *ImageError) {
	return c.SaveOutputsAt(ctx, outputs, outputDir, stem, OutputSource{})
}

// SaveOutputsAt resolves relative image URLs against src.BaseURL before saving.
func (c *Client) SaveOutputsAt(ctx context.Context, outputs []ImageOutput, outputDir, stem string, src OutputSource) ([]string, *ImageError) {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, &ImageError{Kind: ErrOther, Message: "failed to create output directory"}
	}
	paths := make([]string, 0, len(outputs))
	for i, output := range outputs {
		if ctx.Err() != nil {
			return nil, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		base := filepath.Join(outputDir, fmt.Sprintf("%s-%d", stem, i+1))
		saved, err := c.saveOne(ctx, output, base, src)
		if err != nil {
			return nil, err
		}
		paths = append(paths, saved)
	}
	return paths, nil
}

// DecodeOutput resolves one ImageOutput into raw bytes, downloading URL outputs
// without sending any API key and enforcing MaxDownloadBytes.
func (c *Client) DecodeOutput(ctx context.Context, output ImageOutput) (DecodedImage, *ImageError) {
	return c.decodeOutputAt(ctx, output, OutputSource{})
}

// DecodeOutputAt resolves relative image URLs against src.BaseURL before decoding.
func (c *Client) DecodeOutputAt(ctx context.Context, output ImageOutput, src OutputSource) (DecodedImage, *ImageError) {
	return c.decodeOutputAt(ctx, output, src)
}

func (c *Client) decodeOutputAt(ctx context.Context, output ImageOutput, src OutputSource) (DecodedImage, *ImageError) {
	var data []byte
	encoded := strings.TrimSpace(output.Source.Base64)
	raw := strings.TrimSpace(output.Source.URL)
	if encoded == "" && isDataURI(raw) {
		encoded = raw
	}
	if encoded != "" {
		if isDataURI(encoded) {
			header, payload, ok := strings.Cut(encoded, ",")
			if !ok || strings.TrimSpace(payload) == "" {
				return DecodedImage{}, &ImageError{Kind: ErrOther, Message: "image data URI is missing its payload"}
			}
			i := strings.LastIndexByte(header, ';')
			if i < 0 || !strings.EqualFold(strings.TrimSpace(header[i+1:]), "base64") {
				return DecodedImage{}, &ImageError{Kind: ErrOther, Message: "image data URI must use base64 encoding"}
			}
			encoded = payload
		}
		cleaned := strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, encoded)
		if len(cleaned) > base64.StdEncoding.EncodedLen(MaxDownloadBytes) {
			return DecodedImage{}, &ImageError{Kind: ErrOther, Message: "downloaded image exceeds size limit"}
		}
		decoded, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(cleaned)
			if err != nil {
				return DecodedImage{}, &ImageError{Kind: ErrOther, Message: "invalid base64 image payload"}
			}
		}
		data = decoded
	} else if strings.TrimSpace(src.TaskID) != "" {
		// The web canvas never downloads a task output from the URL in the task
		// record: it asks the gateway to serve the bytes of (task, index) with
		// the submitting key. That is the only path that works when the record
		// names upstream storage (or a proxy-internal host) the client cannot
		// reach, which is exactly what used to surface as a network failure.
		downloaded, fetchErr := c.fetchTaskOutput(ctx, src, output.TaskIndex)
		if fetchErr == nil {
			data = downloaded
		} else if (fetchErr.Status == http.StatusNotFound || fetchErr.Status == http.StatusMethodNotAllowed) && raw != "" {
			// Gateways predating the content endpoint still serve the stored
			// URL; keep them working instead of losing an already paid image.
			fallback, urlErr := c.downloadOutputURL(ctx, raw, src.BaseURL)
			if urlErr != nil {
				return DecodedImage{}, fetchErr
			}
			data = fallback
		} else {
			return DecodedImage{}, fetchErr
		}
	} else {
		downloaded, err := c.downloadOutputURL(ctx, raw, src.BaseURL)
		if err != nil {
			return DecodedImage{}, err
		}
		data = downloaded
	}
	if len(data) > MaxDownloadBytes {
		return DecodedImage{}, &ImageError{Kind: ErrOther, Message: "downloaded image exceeds size limit"}
	}
	ext := SniffExtension(data)
	return DecodedImage{
		Data:          data,
		Ext:           ext,
		MimeType:      MimeTypeForExt(ext),
		RevisedPrompt: output.RevisedPrompt,
	}, nil
}

// fetchTaskOutput downloads one task output through the gateway content
// endpoint, the way the web canvas does: GET
// /v1/images/tasks/{taskID}/outputs/{index}/content with the submitting key
// and Accept: image/*. The URL stored in the task record is not used at all.
func (c *Client) fetchTaskOutput(ctx context.Context, src OutputSource, index int) ([]byte, *ImageError) {
	if index < 0 {
		return nil, &ImageError{Kind: ErrOther, Message: "image task output index is invalid"}
	}
	endpoint, err := CheapRouterImageURL(src.BaseURL, fmt.Sprintf("images/tasks/%s/outputs/%d/content", url.PathEscape(strings.TrimSpace(src.TaskID)), index))
	if err != nil {
		return nil, &ImageError{Kind: ErrBadRequest, Message: "invalid image task output endpoint"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, outputFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &ImageError{Kind: ErrOther, Message: "invalid image download request"}
	}
	req.Header.Set("Accept", "image/*")
	authed := requestAuthed(src.APIKey)
	if authed {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(src.APIKey))
	}
	resp, err := c.downloadClient.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		return nil, networkError(http.MethodGet, endpoint, src.APIKey, authed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxErrorBodyBytes))
		ie := statusError(resp.StatusCode, body, src.APIKey, http.MethodGet, endpoint, authed)
		ie.Kind = ErrNetwork
		return nil, ie
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxDownloadBytes+1))
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		return nil, &ImageError{Kind: ErrNetwork, Message: fmt.Sprintf("failed while reading the image from %s", downloadHost(endpoint))}
	}
	if len(data) == 0 {
		return nil, &ImageError{Kind: ErrNetwork, Status: resp.StatusCode, Message: fmt.Sprintf("GET %s on %s returned an empty image", endpointPath(endpoint), downloadHost(endpoint))}
	}
	return data, nil
}

// downloadOutputURL resolves a relative output URL against base and downloads
// it directly, without any credential (the web canvas's standalone helper
// never authenticates an external URL).
func (c *Client) downloadOutputURL(ctx context.Context, raw, base string) ([]byte, *ImageError) {
	resolved, err := ResolveImageURL(raw, base)
	if err != nil {
		return nil, &ImageError{Kind: ErrOther, Message: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resolved, nil)
	if err != nil {
		return nil, &ImageError{Kind: ErrOther, Message: "invalid image download request"}
	}
	resp, err := c.downloadClient.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		return nil, &ImageError{Kind: ErrNetwork, Message: fmt.Sprintf("image download from %s failed (auth: none): %s", downloadHost(resolved), sanitizeSecret(err.Error(), ""))}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ImageError{Kind: ErrNetwork, Status: resp.StatusCode, Message: fmt.Sprintf("image download from %s returned HTTP %d (auth: none)", downloadHost(resolved), resp.StatusCode)}
	}
	downloaded, err := io.ReadAll(io.LimitReader(resp.Body, MaxDownloadBytes+1))
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, &ImageError{Kind: ErrCancelled, Message: "cancelled"}
		}
		return nil, &ImageError{Kind: ErrNetwork, Message: fmt.Sprintf("failed while reading the image from %s", downloadHost(resolved))}
	}
	return downloaded, nil
}

func (c *Client) saveOne(ctx context.Context, output ImageOutput, stemPath string, src OutputSource) (string, *ImageError) {
	decoded, err := c.decodeOutputAt(ctx, output, src)
	if err != nil {
		return "", err
	}
	target := stemPath + "." + decoded.Ext
	tmp := stemPath + ".part"
	if err := os.WriteFile(tmp, decoded.Data, 0o644); err != nil {
		return "", &ImageError{Kind: ErrOther, Message: "failed to write image file"}
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return "", &ImageError{Kind: ErrOther, Message: "failed to finalize image file"}
	}
	return target, nil
}

// ParseOutputs reads either a JSON OpenAI Images response or an SSE stream.
func ParseOutputs(body []byte, secret string) ([]ImageOutput, *ImageError) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, &ImageError{Kind: ErrOther, Message: "empty response from image endpoint"}
	}
	if trimmed[0] == '{' {
		var obj map[string]any
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, &ImageError{Kind: ErrOther, Message: "response was not valid JSON"}
		}
		return outputsFromMap(obj, secret)
	}
	return outputsFromSSE(trimmed, secret)
}

func outputsFromMap(obj map[string]any, secret string) ([]ImageOutput, *ImageError) {
	if rawErr, exists := obj["error"]; exists && rawErr != nil {
		switch v := rawErr.(type) {
		case string:
			return nil, classifyFields(0, "", "", v, secret)
		case map[string]any:
			return nil, classifyObject(0, v, secret)
		}
	}
	rawData, _ := obj["data"].([]any)
	var outputs []ImageOutput
	for _, entry := range rawData {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if out, ok := outputFromMap(m); ok {
			outputs = append(outputs, out)
		}
	}
	if len(outputs) == 0 {
		return nil, &ImageError{Kind: ErrOther, Message: "endpoint returned no images"}
	}
	return outputs, nil
}

func outputFromMap(m map[string]any) (ImageOutput, bool) {
	strField := func(key string) string {
		s, _ := m[key].(string)
		return strings.TrimSpace(s)
	}
	var src ImageSource
	if b64 := strField("b64_json"); b64 != "" {
		src.Base64 = b64
	} else if u := strField("url"); u != "" {
		if isDataURI(u) {
			// Keep the header so decoding can reject non-base64 data URIs.
			src.Base64 = u
		} else {
			src.URL = u
		}
	} else {
		return ImageOutput{}, false
	}
	return ImageOutput{
		Source:        src,
		RevisedPrompt: strField("revised_prompt"),
	}, true
}

func outputsFromSSE(body []byte, secret string) ([]ImageOutput, *ImageError) {
	var outputs []ImageOutput
	var eventName string
	var dataBuf strings.Builder

	flush := func() *ImageError {
		if dataBuf.Len() == 0 {
			return nil
		}
		payload := dataBuf.String()
		dataBuf.Reset()
		var obj map[string]any
		if err := json.Unmarshal([]byte(payload), &obj); err != nil {
			return nil
		}
		kind, _ := obj["type"].(string)
		if eventName == "error" || kind == "error" || obj["error"] != nil {
			errObj := obj["error"]
			if errObj == nil {
				errObj = obj
			}
			switch v := errObj.(type) {
			case string:
				return classifyFields(0, "", "", v, secret)
			case map[string]any:
				return classifyObject(0, v, secret)
			}
		}
		completed := strings.HasSuffix(eventName, ".completed") || strings.HasSuffix(kind, ".completed")
		if completed || (eventName == "" && kind == "") {
			if out, ok := outputFromMap(obj); ok {
				outputs = append(outputs, out)
			} else if batch, err := outputsFromMap(obj, secret); err == nil {
				outputs = append(outputs, batch...)
			}
		}
		return nil
	}

	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64*1024), maxSyncBodyBytes)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return nil, err
			}
			eventName = ""
			continue
		}
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(after)
		} else if after, ok := strings.CutPrefix(line, "data:"); ok {
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(strings.TrimLeft(after, " \t"))
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(outputs) == 0 {
		return nil, &ImageError{Kind: ErrOther, Message: "stream ended without an image"}
	}
	return outputs, nil
}

func parseTaskResponse(body []byte, secret string) (bool, []ImageOutput, *ImageError) {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return false, nil, &ImageError{Kind: ErrOther, Message: "task record was not JSON"}
	}
	status, _ := obj["status"].(string)
	httpStatus := int(floatField(obj, "http_status"))
	switch status {
	case "failed":
		var taskErr *ImageError
		switch v := obj["error"].(type) {
		case map[string]any:
			taskErr = classifyObject(httpStatus, v, secret)
		case string:
			taskErr = classifyFields(httpStatus, "", "", v, secret)
		default:
			taskErr = classifyFields(httpStatus, "", "", "image task failed", secret)
		}
		taskErr.TaskEnded = true
		return false, nil, taskErr
	case "completed":
		if resultMap, ok := obj["result"].(map[string]any); ok {
			outputs, err := taskOutputsFromResult(resultMap, secret)
			if err == nil {
				return true, outputs, nil
			}
			if err.Kind != ErrOther {
				return false, nil, err
			}
		}
		if imgURL, ok := obj["image_url"].(string); ok && strings.TrimSpace(imgURL) != "" {
			return true, []ImageOutput{{Source: ImageSource{URL: strings.TrimSpace(imgURL)}}}, nil
		}
		return false, nil, &ImageError{Kind: ErrOther, Message: "task completed without an image"}
	default:
		// The web canvas keeps polling for any status other than the two
		// terminal ones; the task deadline bounds the wait.
		return false, nil, nil
	}
}

// taskOutputsFromResult maps a task result body onto outputs while keeping each
// entry's original data index, so downloads can address the gateway content
// endpoint of exactly that index, like the web canvas.
func taskOutputsFromResult(resultMap map[string]any, secret string) ([]ImageOutput, *ImageError) {
	if rawErr, exists := resultMap["error"]; exists && rawErr != nil {
		switch v := rawErr.(type) {
		case string:
			return nil, classifyFields(0, "", "", v, secret)
		case map[string]any:
			return nil, classifyObject(0, v, secret)
		}
	}
	rawData, _ := resultMap["data"].([]any)
	var outputs []ImageOutput
	for index, entry := range rawData {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		out, ok := outputFromMap(m)
		if !ok {
			continue
		}
		out.TaskIndex = index
		outputs = append(outputs, out)
	}
	if len(outputs) == 0 {
		return nil, &ImageError{Kind: ErrOther, Message: "endpoint returned no images"}
	}
	return outputs, nil
}

// ClassifyError inspects an HTTP error body (OpenAI or CheapRouter shape) and
// returns a sanitized, categorized ImageError.
func ClassifyError(status int, body []byte, secret string) *ImageError {
	var obj map[string]any
	if json.Unmarshal(body, &obj) == nil {
		if rawErr, ok := obj["error"]; ok && rawErr != nil {
			switch v := rawErr.(type) {
			case map[string]any:
				return classifyObject(status, v, secret)
			case string:
				return classifyFields(status, "", "", v, secret)
			}
		}
		if msg, ok := obj["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return classifyFields(status, "", "", msg, secret)
		}
	}
	text := strings.TrimSpace(string(body))
	if text == "" {
		text = fmt.Sprintf("HTTP %d", status)
	}
	return classifyFields(status, "", "", text, secret)
}

func classifyObject(status int, obj map[string]any, secret string) *ImageError {
	strVal := func(key string) string {
		switch v := obj[key].(type) {
		case string:
			return v
		case float64:
			return fmt.Sprintf("%.0f", v)
		default:
			return ""
		}
	}
	if status == 0 {
		status = int(floatField(obj, "http_status"))
	}
	msg := strings.TrimSpace(strVal("message"))
	if msg == "" {
		msg = "the server gave no reason"
	}
	return classifyFields(status, strVal("type"), strVal("code"), msg, secret)
}

func classifyFields(status int, errType, errCode, message, secret string) *ImageError {
	clean := truncateRunes(sanitizeSecret(strings.TrimSpace(message), secret), 300)
	lower := strings.ToLower(clean)
	is := func(name string) bool {
		return strings.EqualFold(errType, name) || strings.EqualFold(errCode, name)
	}

	var kind ErrorKind
	switch {
	case strings.Contains(lower, "async image tasks are not enabled"):
		kind = ErrAsyncUnavailable
	case strings.Contains(lower, "image generation is not enabled"):
		kind = ErrNoImagePermission
	case is("content_policy_violation") || is("moderation_blocked") ||
		strings.Contains(lower, "content policy") || strings.Contains(lower, "safety system"):
		kind = ErrContentPolicy
	case strings.Contains(lower, "not supported for this platform"):
		kind = ErrWrongPlatform
	case status == http.StatusPaymentRequired:
		kind = ErrUpstreamBalance
	case is("billing_error") || is("insufficient_quota") ||
		strings.Contains(lower, "insufficient balance") || strings.Contains(lower, "insufficient quota") ||
		strings.Contains(lower, "exceeded your current quota") || strings.Contains(lower, "billing hard limit"):
		kind = ErrOwnBalance
	case is("image_task_not_found"):
		kind = ErrTaskLost
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		is("authentication_error") || is("invalid_api_key") ||
		strings.Contains(lower, "invalid api key") || strings.Contains(lower, "incorrect api key"):
		kind = ErrUnauthorized
	case status == http.StatusNotFound || is("model_not_found"):
		kind = ErrModelUnavailable
	case status == http.StatusTooManyRequests || is("rate_limit_error") || is("rate_limit_exceeded") ||
		is("gateway_concurrency_limit") || is("gateway_queue_full"):
		kind = ErrBusy
	case status == http.StatusGatewayTimeout || status == 524 || is("timeout_error"):
		kind = ErrTimeout
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity ||
		is("invalid_request_error") || is("invalid_value") || strings.Contains(lower, "unsupported"):
		kind = ErrBadRequest
	default:
		kind = ErrOther
	}
	return &ImageError{Kind: kind, Status: status, Message: clean}
}

func sanitizeSecret(text, secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" || len(s) < 4 {
		return text
	}
	return strings.ReplaceAll(text, s, "[redacted]")
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func floatField(m map[string]any, key string) float64 {
	v, _ := m[key].(float64)
	return v
}

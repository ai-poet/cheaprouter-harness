package link

import (
	"sync"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestProductVersionConcurrent(t *testing.T) {
	SetProductVersion("")
	t.Cleanup(func() { SetProductVersion("") })
	fallback := CurrentProductVersion()
	const first, second = "1.2.3", "99.88.77-test"
	valid := func(version string) bool {
		return version == fallback || version == first || version == second
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, version := range []string{first, second, ""} {
		workers.Go(func() {
			<-start
			for range 1000 {
				SetProductVersion(version)
			}
		})
	}
	for range 3 {
		workers.Go(func() {
			<-start
			for range 1000 {
				if version := CurrentProductVersion(); !valid(version) {
					t.Errorf("CurrentProductVersion returned %q", version)
					return
				}
				if version := mismatchControllerVersion(t); !valid(*version) {
					t.Errorf("compatibility fault reported version %q", *version)
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
}

func TestProductVersionCompatibilitySnapshot(t *testing.T) {
	SetProductVersion("")
	t.Cleanup(func() { SetProductVersion("") })
	fallback := CurrentProductVersion()

	SetProductVersion("1.2.3")
	snapshot := mismatchControllerVersion(t)
	SetProductVersion("4.5.6")
	if got := CurrentProductVersion(); got != "4.5.6" {
		t.Fatalf("active version = %q, want 4.5.6", got)
	}
	if got := *snapshot; got != "1.2.3" {
		t.Fatalf("previous compatibility fault version = %q, want 1.2.3", got)
	}
	SetProductVersion("")
	if got := CurrentProductVersion(); got != fallback {
		t.Fatalf("reset version = %q, want default %q", got, fallback)
	}
}

func mismatchControllerVersion(t *testing.T) *string {
	t.Helper()
	fault, ok := CheckHost(nil, nil).(*protocol.Fault)
	if !ok || fault.Details == nil {
		t.Error("expected a compatibility fault")
		return new(string)
	}
	details, ok := fault.Details.Data.(protocol.FaultDetailsVersionMismatchPayload)
	if !ok || details.Controller == nil {
		t.Errorf("missing controller version in compatibility fault: %+v", fault.Details)
		return new(string)
	}
	return details.Controller
}

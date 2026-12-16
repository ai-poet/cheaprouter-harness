package main

import (
	"sync"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/node/telemetry"
	"github.com/egoist/mygo"
)

func TestInterfaceReportsConcurrentStartWatchClose(t *testing.T) {
	reports := &interfaceReports{
		directory: t.TempDir(),
		visible:   make(map[*mygo.Window]bool),
		crash:     &telemetry.Crash{},
	}
	t.Cleanup(reports.close)
	reports.start(nil)
	app := &shell.App{}
	reports.watch(&mygo.Window{}, app)
	if app.Hooks.BeforeFrame == nil || reports.crash != nil || reports.offSuspend == nil || reports.offResume == nil {
		t.Fatal("watchdog not armed or crash retained")
	}
	app.Hooks.BeforeFrame(nil)
	original := reports.currentWatchdog()
	reports.start(nil)
	if original == nil || reports.currentWatchdog() != original {
		t.Fatal("repeated start detached the window heartbeat")
	}
	resume, end := reports.pause(), reports.extend(time.Second)

	// Window hooks run on one interface thread while the backend restarts
	// the watchdog or shuts down during a profile restore.
	var workers sync.WaitGroup
	begin := make(chan struct{})
	workers.Go(func() {
		<-begin
		for range 32 {
			reports.start(nil)
		}
	})
	workers.Go(func() {
		<-begin
		reports.close()
		reports.close()
	})
	close(begin)
	for range 32 {
		reports.watch(&mygo.Window{}, &shell.App{})
		reports.mu.Lock()
		reports.applyLocked()
		reports.mu.Unlock()
		reports.pause()()
		reports.extend(time.Second)()
		app.Hooks.BeforeFrame(nil)
	}
	workers.Wait()

	// Outstanding UI callbacks may arrive after shutdown; a late start
	// must not leave a new watchdog or power subscriptions behind.
	resume()
	end()
	app.Hooks.BeforeFrame(nil)
	reports.start(nil)
	if reports.currentWatchdog() != nil || reports.offSuspend != nil || reports.offResume != nil {
		t.Fatal("closed reports still own a watchdog or power subscription")
	}
}

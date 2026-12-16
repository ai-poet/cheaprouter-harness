package main

import (
	"log"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/node/logging"
	"github.com/ai-poet/cheaprouter-harness/internal/node/telemetry"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// firstFrameGrace covers first-frame GPU shader pipeline compilation (such as
// Metal makePipelines on Intel macOS) while still reporting real deadlocks past 30s.
const firstFrameGrace = 30 * time.Second

// interfaceReports keeps the interface's crash and hang traces beside the
// application's log, and reports them while error reports are on.
type interfaceReports struct {
	directory string

	// Profile replacement can close the backend off the interface thread.
	mu                    sync.Mutex
	visible               map[*mygo.Window]bool
	closed                bool
	crash                 *telemetry.Crash
	capturing             bool
	watchdog              *telemetry.Watchdog
	offSuspend, offResume func()
}

// catchCrashes runs once the log is installed. MyGo has no hook that
// recovers a panic of the interface thread, so a panic still ends the
// process with its traceback; the runtime now also copies that traceback
// into the log directory, and the next launch reduces and reports it.
func catchCrashes() *interfaceReports {
	logs := logging.Directory()
	if logs == "" {
		return nil
	}
	reports := &interfaceReports{directory: filepath.Join(logs, "desktop"), visible: map[*mygo.Window]bool{}}
	var err error
	if reports.crash, err = telemetry.CatchCrashes(reports.directory); err != nil {
		log.Printf("crash traces: %v", err)
	} else {
		reports.capturing = true
	}
	return reports
}

// start reports the previous run's crash and arms the hang watchdog. The
// heartbeat runs on the interface thread without drawing a frame.
func (reports *interfaceReports) start(control *telemetry.Control) {
	if reports == nil {
		return
	}
	reports.mu.Lock()
	defer reports.mu.Unlock()
	if reports.closed {
		return
	}
	if reports.watchdog != nil {
		reports.applyLocked()
		return
	}
	control.ReportCrash(reports.crash)
	reports.crash = nil
	watchdog := telemetry.NewWatchdog(telemetry.WatchdogOptions{
		Ping: mygo.App.WhenReady, Directory: reports.directory, Control: control,
	})
	reports.watchdog = watchdog
	reports.applyLocked()
	reports.offSuspend = mygo.Power.OnSuspend(func() { watchdog.Suspended(true) })
	reports.offResume = mygo.Power.OnResume(func() { watchdog.Suspended(false) })
}

// Watchdog methods remain safe after Close, including delayed frame callbacks.
func (reports *interfaceReports) currentWatchdog() *telemetry.Watchdog {
	if reports == nil {
		return nil
	}
	reports.mu.Lock()
	defer reports.mu.Unlock()
	return reports.watchdog
}

// watch follows one window: each frame it starts is interface activity, and
// a hang counts only while some window is on screen.
func (reports *interfaceReports) watch(window *mygo.Window, app *shell.App) {
	watchdog := reports.currentWatchdog()
	if watchdog == nil {
		return
	}
	presented := false
	var endWarmup func()
	before := app.Hooks.BeforeFrame
	app.Hooks.BeforeFrame = func(c *ui.Context) {
		if !presented {
			presented = true
			end := watchdog.Extend(firstFrameGrace)
			endWarmup = end
			watchdog.Touch()
			mygo.App.WhenReady(func() {
				end()
				watchdog.Touch()
			})
		} else {
			watchdog.Touch()
		}
		if before != nil {
			before(c)
		}
	}
	shown := func(visible bool) func() {
		return func() {
			reports.mu.Lock()
			defer reports.mu.Unlock()
			reports.visible[window] = visible
			reports.applyLocked()
		}
	}
	shown(true)()
	window.OnShow(shown(true))
	window.OnRestore(shown(true))
	window.OnHide(shown(false))
	window.OnMinimize(shown(false))
	window.OnClosed(func() {
		if endWarmup != nil {
			endWarmup()
		}
		reports.mu.Lock()
		defer reports.mu.Unlock()
		delete(reports.visible, window)
		reports.applyLocked()
	})
}

func (reports *interfaceReports) pause() func() {
	return reports.currentWatchdog().Pause()
}

func (reports *interfaceReports) extend(limit time.Duration) func() {
	return reports.currentWatchdog().Extend(limit)
}

func callPause(pause func() func()) func() {
	if pause == nil {
		return func() {}
	}
	return pause()
}

func (reports *interfaceReports) applyLocked() {
	watchdog := reports.watchdog
	if watchdog == nil {
		return
	}
	visible := false
	for _, shown := range reports.visible {
		visible = visible || shown
	}
	watchdog.Visible(visible)
}

func (reports *interfaceReports) stopWatchdogLocked() {
	if reports.offSuspend != nil {
		reports.offSuspend()
		reports.offSuspend = nil
	}
	if reports.offResume != nil {
		reports.offResume()
		reports.offResume = nil
	}
	if reports.watchdog != nil {
		reports.watchdog.Close()
		reports.watchdog = nil
	}
}

func (reports *interfaceReports) close() {
	if reports == nil {
		return
	}
	reports.mu.Lock()
	defer reports.mu.Unlock()
	reports.closed = true
	reports.crash = nil
	reports.stopWatchdogLocked()
	if reports.capturing {
		reports.capturing = false
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	}
}

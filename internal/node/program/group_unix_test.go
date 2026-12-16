//go:build unix && !aix && !solaris

package program

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestKillDirectChildOutsideOriginalGroup(t *testing.T) {
	if os.Getenv("PROGRAM_LEAVE_GROUP") == "1" {
		// A group leader cannot call setsid directly. Joining the
		// parent's group first leaves the original group empty.
		parent, err := syscall.Getpgid(os.Getppid())
		if err != nil || syscall.Setpgid(0, parent) != nil {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stdout, os.Getpid())
		time.Sleep(30 * time.Second)
		return
	}
	spec := fixtureSpec(t, "")
	spec.Args = []string{"-test.run=^TestKillDirectChildOutsideOriginalGroup$"}
	spec.Env = map[string]string{"PROGRAM_LEAVE_GROUP": "1"}
	process, err := Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	pid, _, _ := started(t, process)
	killed := make(chan struct{})
	go func() {
		process.Kill()
		close(killed)
	}()
	select {
	case <-killed:
		if alive(pid) {
			t.Fatalf("Kill returned without reaping child %d", pid)
		}
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("Kill waited for the child that changed groups")
	}
}

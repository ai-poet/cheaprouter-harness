//go:build integration && (darwin || linux)

package process

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/git"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestNativeCommandBinding(t *testing.T) {
	for _, access := range []protocol.ProcessAccess{protocol.ProcessAccessUnrestricted, protocol.ProcessAccessWorkspace} {
		t.Run(string(access), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			persisted := make(chan Finished, 1)
			service, err := New(Options{Profile: t.TempDir(),
				Environment:    NewEnvironment([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}),
				CaptureManaged: git.New(git.Options{}).CaptureManaged,
				Finished:       func(_ context.Context, result Finished) error { persisted <- result; return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			pids, closed := make(chan int, 1), make(chan struct{}, 1)
			const displayCommand = "exit 88"
			binding := &CommandBinding{
				Argv: []string{"/bin/sh", "-c", `
printf 'out:%s' "$LEFT"
printf 'err:%s' "$LEFT" >&2
read -r suffix || exit 1
printf '%s:done' "$suffix"
printf '%s:done' "$suffix" >&2`},
				Environment: func(values map[string]string) { values["LEFT"] = "fixture-" },
				Started:     func(pid int) { pids <- pid },
				Close:       func() { closed <- struct{}{} },
				Redactions:  [][]byte{[]byte("fixture-token")},
			}
			launch := Launch{ID: protocol.NewRequestID(), Session: protocol.NewSessionID(), Turn: protocol.NewTurnID(),
				Root: t.TempDir(), Command: displayCommand, Binding: binding, Access: access, TimeoutMs: 10000}
			info, err := service.Start(launch)
			if err != nil {
				t.Fatal(err)
			}
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				live, err := service.Read(info.Session, info.ID)
				if err != nil {
					t.Fatal(err)
				}
				if live.Info.Status.Kind != "running" {
					t.Fatalf("command stopped before the suffix was sent: %+v", live)
				}
				if !strings.HasPrefix("out:", live.Stdout.Text) || !strings.HasPrefix("err:", live.Stderr.Text) {
					t.Fatalf("unexpected live output before the suffix: %+v", live)
				}
				if live.Stdout.Text == "out:" && live.Stderr.Text == "err:" {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("command did not publish both stream markers")
				case <-ticker.C:
				}
			}
			select {
			case pid := <-pids:
				if pid <= 1 || pid == os.Getpid() {
					t.Fatalf("invalid child PID %d", pid)
				}
			default:
				t.Fatal("missing Started callback")
			}
			select {
			case <-closed:
				t.Fatal("binding closed while the command was running")
			default:
			}
			if _, err := service.Write(info.Session, info.ID, "token\n", nil); err != nil {
				t.Fatal(err)
			}
			select {
			case result := <-persisted:
				got := result.Snapshot
				outcome, ok := got.Info.Status.Data.(protocol.ProcessOutcome)
				if got.Info.Command != displayCommand || got.Info.Status.Kind != "finished" ||
					!ok || outcome.Kind != "exited" || outcome.Data != int32(0) ||
					got.Stdout.Text != "out:<redacted>:done" || got.Stderr.Text != "err:<redacted>:done" {
					t.Fatalf("unexpected retained command: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("command completion was not persisted")
			}
			select {
			case <-closed:
			default:
				t.Fatal("binding did not close before persistence")
			}
		})
	}
}

func TestNativeCommandBindingClosesOnLaunchFailure(t *testing.T) {
	service, err := New(Options{Profile: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	closed, started := false, false
	const name = "private-binding-executable"
	launch := Launch{ID: protocol.NewRequestID(), Root: t.TempDir(), Command: "fixture", TimeoutMs: 1000, Access: protocol.ProcessAccessUnrestricted,
		Binding: &CommandBinding{Argv: []string{filepath.Join(t.TempDir(), name)}, Close: func() { closed = true }, Started: func(int) { started = true }},
	}
	if _, err := service.Execute(t.Context(), launch); err == nil || strings.Contains(err.Error(), name) {
		t.Fatalf("expected a launch failure without the binding executable: %v", err)
	}
	if !closed || started {
		t.Fatalf("failed launch callbacks: closed=%t started=%t", closed, started)
	}
}

func TestNativeCommandLifecycle(t *testing.T) {
	ctx := context.Background()
	service, err := New(Options{Profile: t.TempDir(), Environment: NewEnvironment([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}), CaptureManaged: git.New(git.Options{}).CaptureManaged})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	root := t.TempDir()
	launch := Launch{ID: protocol.NewRequestID(), Session: protocol.NewSessionID(), Turn: protocol.NewTurnID(), Root: root, Command: "printf stdout; printf stderr >&2; exit 7", Access: protocol.ProcessAccessUnrestricted, TimeoutMs: 10000}
	result, err := service.Execute(ctx, launch)
	if err != nil || result.Outcome.Kind != "exited" || result.Stdout.Text != "stdout" || result.Stderr.Text != "stderr" {
		t.Fatal(result, err)
	}
	code, ok := result.Outcome.Data.(int32)
	if !ok || code != 7 {
		t.Fatal(result.Outcome)
	}
	launch.ID, launch.Command, launch.Pty = protocol.NewRequestID(), "read value; printf 'received:%s' \"$value\"", true
	info, err := service.Start(launch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Write(info.Session, info.ID, "fixture\n", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Wait(ctx, info.Session, info.ID, 30000, "received:fixture"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.Read(info.Session, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Stdout.Text == "" {
		t.Fatal("native PTY returned no output")
	}
	launch.ID, launch.Pty, launch.Command = protocol.NewRequestID(), false, "printf inside > allowed; printf outside > "+shellQuote(filepath.Join(t.TempDir(), "denied"))+" 2>/dev/null; test $? -ne 0"
	launch.Access = protocol.ProcessAccessWorkspace
	result, err = service.Execute(ctx, launch)
	if err != nil || result.Outcome.Kind != "exited" {
		t.Fatal(result, err)
	}
	code, ok = result.Outcome.Data.(int32)
	if !ok || code != 0 {
		t.Fatal("sandbox allowed outside write", result)
	}
	if value, err := os.ReadFile(filepath.Join(root, "allowed")); err != nil || string(value) != "inside" {
		t.Fatal(string(value), err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	launch.ID, launch.Access = protocol.NewRequestID(), protocol.ProcessAccessUnrestricted
	launch.Command = fmt.Sprintf("nc -z -w 1 127.0.0.1 %d", listener.Addr().(*net.TCPAddr).Port)
	result, err = service.Execute(ctx, launch)
	if err != nil || result.Outcome.Kind != "exited" {
		t.Fatal("network fixture baseline failed", result, err)
	}
	if code, ok := result.Outcome.Data.(int32); !ok || code != 0 {
		t.Fatal("network fixture baseline did not connect", result)
	}
	launch.ID, launch.Access = protocol.NewRequestID(), protocol.ProcessAccessWorkspace
	result, err = service.Execute(ctx, launch)
	if err != nil || result.Outcome.Kind != "exited" {
		t.Fatal(result, err)
	}
	if code, ok := result.Outcome.Data.(int32); !ok || code == 0 {
		t.Fatal("sandbox allowed network access", result)
	}
}

func TestNativeSandboxDefaultReadAndCredentialDeny(t *testing.T) {
	ctx := context.Background()
	home, profile, external, root := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	var credentialChecks strings.Builder
	for _, relative := range credentialFixtures {
		path := filepath.Join(home, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("credential-fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&credentialChecks, "test -z \"$(cat %s 2>/dev/null || :)\" || exit 12\n", shellQuote(path))
	}
	profileSecret := filepath.Join(profile, "node.db")
	if err := os.WriteFile(profileSecret, []byte("SAILRY-PROFILE-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	externalAsset := filepath.Join(external, "cache.txt")
	if err := os.WriteFile(externalAsset, []byte("shared-cache-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitConfig := filepath.Join(root, ".git", "config")
	if err := os.MkdirAll(filepath.Dir(gitConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitConfig, []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	service, err := New(Options{Profile: profile, Environment: NewEnvironment([]string{"PATH=/usr/bin:/bin", "HOME=" + home}), CaptureManaged: git.New(git.Options{}).CaptureManaged})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	cmd := fmt.Sprintf(`set -eu
# External non-sensitive paths are readable (default-allow read) but never writable.
test "$(cat %s)" = "shared-cache-ok"
if printf hacked > %s 2>/dev/null; then exit 11; fi
# User credentials and Sailry profile data are unreadable.
%s
if cat %s >/dev/null 2>&1; then exit 13; fi
# Existing .git metadata is protected from writes.
if printf bad >> %s 2>/dev/null; then exit 14; fi
# Workspace and TMPDIR remain writable.
printf ok > "$TMPDIR/scratch.txt"
test "$(cat "$TMPDIR/scratch.txt")" = "ok"
printf ok > work.txt
`, shellQuote(externalAsset), shellQuote(filepath.Join(external, "denied.txt")), credentialChecks.String(), shellQuote(profileSecret), shellQuote(gitConfig))

	result, err := service.Execute(ctx, Launch{
		ID: protocol.NewRequestID(), Session: protocol.NewSessionID(), Turn: protocol.NewTurnID(),
		Root: root, Command: cmd, Access: protocol.ProcessAccessWorkspace, TimeoutMs: 10000,
	})
	if err != nil || result.Outcome.Kind != "exited" {
		t.Fatalf("sandbox security check failed: %+v, %v", result, err)
	}
	if code, ok := result.Outcome.Data.(int32); !ok || code != 0 {
		t.Fatalf("sandbox security check exited %v: stdout=%q stderr=%q", result.Outcome.Data, result.Stdout.Text, result.Stderr.Text)
	}
}

func TestNativeSandboxReadOnlyDeniesWorkspaceWrites(t *testing.T) {
	ctx := context.Background()
	home, profile, root := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "readme.txt"), []byte("hello-readonly"), 0o644); err != nil {
		t.Fatal(err)
	}
	service, err := New(Options{Profile: profile, Environment: NewEnvironment([]string{"PATH=/usr/bin:/bin", "HOME=" + home}), CaptureManaged: git.New(git.Options{}).CaptureManaged})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	cmd := `set -eu
test "$(cat readme.txt)" = "hello-readonly"
printf scratch-ok > "$TMPDIR/scratch.txt"
test "$(cat "$TMPDIR/scratch.txt")" = "scratch-ok"
if printf mut > mutated.txt 2>/dev/null; then exit 21; fi
if printf mut >> readme.txt 2>/dev/null; then exit 22; fi
`
	result, err := service.Execute(ctx, Launch{
		ID: protocol.NewRequestID(), Session: protocol.NewSessionID(), Turn: protocol.NewTurnID(),
		Root: root, Command: cmd, Access: protocol.ProcessAccessWorkspace, ReadOnly: true, TimeoutMs: 10000,
	})
	if err != nil || result.Outcome.Kind != "exited" {
		t.Fatalf("read-only sandbox check failed: %+v, %v", result, err)
	}
	if code, ok := result.Outcome.Data.(int32); !ok || code != 0 {
		t.Fatalf("read-only sandbox check exited %v: stdout=%q stderr=%q", result.Outcome.Data, result.Stdout.Text, result.Stderr.Text)
	}
	if _, err := os.Stat(filepath.Join(root, "mutated.txt")); !os.IsNotExist(err) {
		t.Fatalf("read-only sandbox allowed creating mutated.txt: %v", err)
	}
}

func TestNativeSandboxLateXDGGitCredential(t *testing.T) {
	home, config, root := t.TempDir(), t.TempDir(), t.TempDir()
	env := NewEnvironment([]string{"HOME=" + home, "XDG_CONFIG_HOME=" + config, "PATH=/usr/bin:/bin"})
	path := filepath.Join(config, "git", "credentials")
	sibling := filepath.Join(config, "tools")
	if err := os.WriteFile(sibling, []byte("offline"), 0600); err != nil {
		t.Fatal(err)
	}
	launch := Launch{Root: root, Profile: t.TempDir(), Access: protocol.ProcessAccessWorkspace,
		Command: fmt.Sprintf(`set -eu; test "$(cat %s)" = offline; test -z "$(cat %s 2>/dev/null || :)"`, shellQuote(sibling), shellQuote(path))}
	cmd, release, err := prepareCommand(launch, env, root, "", git.New(git.Options{}).CaptureManaged)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// Publish the credential after the mount arguments have been captured.
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("credential-fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("late Git credential check: %v: %s", err, output)
	}
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/engine"
	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/node/process"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
)

type moduleFixture string

func (m moduleFixture) ID() string                  { return string(m) }
func (moduleFixture) ReplacesPlugins() []string     { return nil }
func (moduleFixture) Catalog() []moduleapi.ToolMeta { return nil }
func (moduleFixture) ToolsForTurn(context.Context, moduleapi.Host, *store.AgentInvocation) ([]engine.Tool, error) {
	return nil, errors.New("lifecycle must not load module tools")
}

type moduleServiceFixture struct {
	moduleFixture
	events   *[]string
	path     string
	openErr  error
	closeErr error
}

func (m moduleServiceFixture) OpenModuleService(ctx context.Context, path string) (moduleapi.ModuleService, error) {
	*m.events = append(*m.events, "open "+m.ID())
	got, gotErr := os.Stat(path)
	want, wantErr := os.Stat(m.path)
	if err := errors.Join(gotErr, wantErr); err != nil {
		return nil, err
	}
	if !os.SameFile(got, want) {
		return nil, fmt.Errorf("profile path = %q, want %q", path, m.path)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if m.openErr != nil {
		return nil, m.openErr
	}
	return moduleCloser(func() error {
		*m.events = append(*m.events, "close "+m.ID())
		if !errors.Is(ctx.Err(), context.Canceled) {
			return errors.New("module context is still live during close")
		}
		return m.closeErr
	}), nil
}

type moduleCloser func() error

func (close moduleCloser) Close() error { return close() }

func startModuleFixture(t *testing.T, path string, modules ...moduleapi.Module) (*Node, error) {
	t.Helper()
	environment := process.NewEnvironment([]string{"PATH=/usr/bin:/bin"})
	node, err := StartWithOptions(t.Context(), path, Options{
		Assembly: moduleapi.Assembly{Modules: modules}, Environment: &environment, MCP: fixtureMCPOptions(),
	})
	if node != nil {
		t.Cleanup(func() { _ = node.Stop(context.Background()) })
	}
	return node, err
}

func requireModuleEvents(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("module events = %v, want %v", got, want)
	}
}

func requireModuleProfileReleased(t *testing.T, path string) {
	t.Helper()
	profile, err := OpenProfile(t.Context(), path)
	if err != nil {
		t.Fatalf("reopen profile: %v", err)
	}
	if err := profile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestModuleLifecycleEmptyAssembly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		modules []moduleapi.Module
	}{
		{name: "zero"},
		{name: "explicitly empty", modules: []moduleapi.Module{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "profile")
			node, err := startModuleFixture(t, path, tc.modules...)
			if err != nil {
				t.Fatal(err)
			}
			if node.modules.Modules != nil || node.registeredModules != nil {
				t.Fatal("empty assembly retained module state")
			}
			if _, err := node.Snapshot(t.Context()); err != nil {
				t.Fatalf("read ordinary Node snapshot: %v", err)
			}
			if err := node.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireModuleProfileReleased(t, path)
		})
	}
}

func TestModuleLifecycleStartAndStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile")
	var events []string
	first := moduleServiceFixture{moduleFixture: "first", events: &events, path: path}
	second := moduleServiceFixture{moduleFixture: "second", events: &events, path: path}
	node, err := startModuleFixture(t, path, first, moduleFixture("tools-only"), second)
	if err != nil {
		t.Fatal(err)
	}
	requireModuleEvents(t, events, "open first", "open second")
	if len(node.registeredModules) != 3 || node.registeredModules[1].id != "tools-only" || node.registeredModules[1].service != nil {
		t.Fatalf("unexpected registrations: %+v", node.registeredModules)
	}
	for range 2 {
		if err := node.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireModuleEvents(t, events, "open first", "open second", "close second", "close first")
	}
}

func TestModuleLifecycleRejectsDuplicateIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile")
	var events []string
	first := moduleServiceFixture{moduleFixture: "duplicate", events: &events, path: path}
	node, err := startModuleFixture(t, path, first, moduleFixture("duplicate"))
	if node != nil || err == nil || !strings.Contains(err.Error(), `duplicate native module "duplicate"`) {
		t.Fatalf("duplicate assembly returned Node %v and error %v", node != nil, err)
	}
	requireModuleEvents(t, events)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("duplicate assembly touched the profile: stat error %v", err)
	}
}

func TestModuleLifecycleRollsBackOpenFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile")
	var events []string
	openErr, closeErr := errors.New("open failed"), errors.New("rollback close failed")
	first := moduleServiceFixture{moduleFixture: "first", events: &events, path: path, closeErr: closeErr}
	second := moduleServiceFixture{moduleFixture: "second", events: &events, path: path, openErr: openErr}
	third := moduleServiceFixture{moduleFixture: "third", events: &events, path: path}
	node, err := startModuleFixture(t, path, first, second, third)
	if node != nil || !errors.Is(err, openErr) || !errors.Is(err, closeErr) {
		t.Fatalf("failed assembly returned Node %v and error %v", node != nil, err)
	}
	if !strings.Contains(err.Error(), `open native module "second"`) {
		t.Fatalf("open error does not identify the module: %v", err)
	}
	requireModuleEvents(t, events, "open first", "open second", "close first")
	requireModuleProfileReleased(t, path)
}

func TestModuleLifecycleJoinsCloseErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile")
	var events []string
	firstErr, lastErr := errors.New("first failed to close"), errors.New("last failed to close")
	first := moduleServiceFixture{moduleFixture: "first", events: &events, path: path, closeErr: firstErr}
	middle := moduleServiceFixture{moduleFixture: "middle", events: &events, path: path}
	last := moduleServiceFixture{moduleFixture: "last", events: &events, path: path, closeErr: lastErr}
	node, err := startModuleFixture(t, path, first, middle, last)
	if err != nil {
		t.Fatal(err)
	}
	err = node.Stop(t.Context())
	for _, expected := range []struct {
		err error
		id  string
	}{{firstErr, "first"}, {lastErr, "last"}} {
		if !errors.Is(err, expected.err) || !strings.Contains(err.Error(), fmt.Sprintf("close native module %q", expected.id)) {
			t.Fatalf("shutdown error %v does not include %q: %v", err, expected.id, expected.err)
		}
	}
	requireModuleEvents(t, events, "open first", "open middle", "open last", "close last", "close middle", "close first")
	requireModuleProfileReleased(t, path)
}

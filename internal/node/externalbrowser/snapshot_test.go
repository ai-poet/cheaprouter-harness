package externalbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/MoeForge/moejs"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestSnapshotProtocolAndValidation(t *testing.T) {
	encoded, err := json.Marshal(protocol.ExternalBrowserActionSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `"snapshot"` {
		t.Fatalf("marshaled action = %s, want \"snapshot\"", encoded)
	}
	var decoded protocol.ExternalBrowserAction
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != protocol.ExternalBrowserActionSnapshot {
		t.Fatalf("decoded action = %q, want %q", decoded, protocol.ExternalBrowserActionSnapshot)
	}
	if !protocol.ExternalBrowserActionSnapshot.ReadOnly() {
		t.Fatal("snapshot action must be read-only")
	}
	if operations[protocol.ExternalBrowserActionSnapshot] == nil {
		t.Fatal("snapshot operation is not registered")
	}

	for _, valid := range []string{
		`{}`,
		`{"viewport_only":false}`,
		`{"viewport_only":true,"max_elements":1}`,
		`{"max_elements":120}`,
		`{"max_elements":200}`,
	} {
		if _, err := Validate(protocol.ExternalBrowserActionSnapshot, json.RawMessage(valid)); err != nil {
			t.Fatalf("Validate(%s) failed: %v", valid, err)
		}
	}

	for _, tc := range []struct {
		arguments string
		want      string
	}{
		{`{"viewport_only":"true"}`, "browser snapshot viewport_only must be a boolean"},
		{`{"viewport_only":1}`, "browser snapshot viewport_only must be a boolean"},
		{`{"viewport_only":null}`, "browser snapshot viewport_only must be a boolean"},
		{`{"max_elements":0}`, "browser snapshot max_elements must be a positive integer"},
		{`{"max_elements":-5}`, "browser snapshot max_elements must be a positive integer"},
		{`{"max_elements":1.5}`, "browser snapshot max_elements must be a positive integer"},
		{`{"max_elements":"10"}`, "browser snapshot max_elements must be a positive integer"},
		{`{"max_elements":true}`, "browser snapshot max_elements must be a positive integer"},
		{`{"max_elements":null}`, "browser snapshot max_elements must be a positive integer"},
		{`{"max_elements":1e20}`, "browser snapshot max_elements must be a positive integer"},
	} {
		_, err := Validate(protocol.ExternalBrowserActionSnapshot, json.RawMessage(tc.arguments))
		var got *protocol.Fault
		if !errors.As(err, &got) || got.Code != protocol.ErrorCodeInvalidRequest || !strings.Contains(got.Message, tc.want) {
			t.Fatalf("Validate(%s) = %v, want invalid_request containing %q", tc.arguments, err, tc.want)
		}
	}

	for _, tc := range []struct {
		in           map[string]any
		wantViewport bool
		wantMax      int64
	}{
		{map[string]any{}, false, snapshotDefaultElements},
		{map[string]any{"viewport_only": true, "max_elements": float64(50)}, true, 50},
		{map[string]any{"max_elements": float64(250)}, false, snapshotMaxElements},
		{map[string]any{"max_elements": float64(0)}, false, 1},
	} {
		got := snapshotArguments(tc.in)
		if got["viewport_only"] != tc.wantViewport || got["max_elements"] != tc.wantMax {
			t.Fatalf("snapshotArguments(%v) = %v, want viewport_only=%v max_elements=%d", tc.in, got, tc.wantViewport, tc.wantMax)
		}
	}
}

func TestSnapshotScriptIsStrictlyReadOnly(t *testing.T) {
	for _, forbidden := range []string{"data-sailry-ref", "setAttribute", "removeAttribute"} {
		if strings.Contains(snapshotScript, forbidden) {
			t.Fatalf("snapshotScript must stay strictly read-only and never reference %q", forbidden)
		}
	}
}

func runSnapshotFixture(t *testing.T, fixtureJS string, args map[string]any) map[string]any {
	t.Helper()
	encodedArgs, err := json.Marshal(snapshotArguments(args))
	if err != nil {
		t.Fatal(err)
	}
	vm := moejs.NewRuntime(moejs.Options{MemoryLimit: 32 * 1024 * 1024})
	source := fixtureJS + "\nJSON.stringify((" + snapshotScript + ")(" + string(encodedArgs) + "));"
	compiled, err := moejs.CompileScriptWith("snapshot-test", source, moejs.CompileOptions{Context: context.Background()})
	if err != nil {
		t.Fatalf("compile snapshot fixture: %v", err)
	}
	val, err := vm.RunScript(compiled)
	if err != nil {
		t.Fatalf("run snapshot fixture: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(val.String()), &out); err != nil {
		t.Fatalf("unmarshal snapshot output %q: %v", val.String(), err)
	}
	return out
}

func TestSnapshotScriptAlgorithm(t *testing.T) {
	const helpers = `
function makeEl(spec) {
  const attrs = spec.attrs || {};
  const style = Object.assign({ visibility: 'visible', display: 'block', opacity: '1' }, spec.style || {});
  const rect = Object.assign({ top: 10, left: 10, bottom: 40, right: 120, width: 110, height: 30 }, spec.rect || {});
  return {
    tagName: (spec.tag || 'BUTTON').toUpperCase(),
    innerText: spec.innerText || '',
    disabled: !!spec.disabled,
    checked: !!spec.checked,
    value: spec.value || '',
    href: spec.href || '',
    options: spec.options || null,
    _style: style,
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
    setAttribute() { throw new Error('DOM mutation via setAttribute is forbidden'); },
    removeAttribute() { throw new Error('DOM mutation via removeAttribute is forbidden'); },
    getBoundingClientRect() { return rect; },
  };
}
const NodeFilter = { SHOW_TEXT: 4 };
`

	t.Run("filters visibility, orders in-viewport first, omits passwords and never mutates DOM", func(t *testing.T) {
		fixture := helpers + `
const belowFold = makeEl({ tag: 'a', attrs: { id: 'more' }, innerText: 'More info', href: 'https://example.com/more', rect: { top: 1200, left: 10, bottom: 1230, right: 100, width: 90, height: 30 } });
const hiddenZero = makeEl({ tag: 'button', innerText: 'Zero', rect: { width: 0, height: 0, top: 0, left: 0, bottom: 0, right: 0 } });
const hiddenDisplay = makeEl({ tag: 'button', innerText: 'Hidden', style: { display: 'none' } });
const hiddenOpacity = makeEl({ tag: 'button', innerText: 'Invisible', style: { opacity: '0' } });
const secretInput = makeEl({ tag: 'input', attrs: { id: 'pwd', type: 'password', name: 'password', placeholder: 'Secret' }, value: 'hunter2' });
const emailInput = makeEl({ tag: 'input', attrs: { id: 'email', type: 'email', name: 'email', 'aria-label': 'Work email' }, value: 'dev@example.com' });
const checkInput = makeEl({ tag: 'input', attrs: { type: 'checkbox', name: 'agree' }, checked: true });
const selectEl = makeEl({ tag: 'select', attrs: { id: 'plan', name: 'plan' }, value: 'pro', options: [
  { value: 'free', label: 'Free', selected: false, disabled: false },
  { value: 'pro', label: 'Pro', selected: true, disabled: false },
] });
const disabledBtn = makeEl({ tag: 'button', attrs: { id: 'submit', role: 'button' }, innerText: '  Save   Now ', disabled: true });

const textNodes = [
  { textContent: '  Hello   World  ', parentElement: { tagName: 'H1', _style: { visibility: 'visible', display: 'block' } } },
  { textContent: 'console.log("skip")', parentElement: { tagName: 'SCRIPT', _style: { visibility: 'visible', display: 'block' } } },
  { textContent: '.hidden{}', parentElement: { tagName: 'STYLE', _style: { visibility: 'visible', display: 'block' } } },
  { textContent: 'Invisible text', parentElement: { tagName: 'P', _style: { visibility: 'hidden', display: 'block' } } },
  { textContent: 'Visible body line', parentElement: { tagName: 'P', _style: { visibility: 'visible', display: 'block' } } },
];

const window = {
  innerWidth: 1280,
  innerHeight: 800,
  scrollX: 0,
  scrollY: 120,
  location: { href: 'https://example.com/form' },
  getComputedStyle(el) { return el._style || { visibility: 'visible', display: 'block', opacity: '1' }; },
};
const document = {
  title: 'Fixture Page',
  body: {},
  documentElement: { scrollHeight: 2400 },
  querySelectorAll() { return [belowFold, hiddenZero, hiddenDisplay, hiddenOpacity, secretInput, emailInput, checkInput, selectEl, disabledBtn]; },
  createTreeWalker() {
    let idx = -1;
    return {
      currentNode: null,
      nextNode() {
        idx++;
        if (idx >= textNodes.length) return false;
        this.currentNode = textNodes[idx];
        return true;
      },
    };
  },
};
`
		got := runSnapshotFixture(t, fixture, map[string]any{})
		if got["success"] != true || got["url"] != "https://example.com/form" || got["title"] != "Fixture Page" {
			t.Fatalf("unexpected header: %+v", got)
		}
		if got["truncated"] != false {
			t.Fatalf("unexpected truncation: %+v", got["truncated"])
		}
		if got["text"] != "Hello World\nVisible body line" {
			t.Fatalf("text = %q, want visible text only", got["text"])
		}
		elements := got["elements"].([]any)
		if len(elements) != 6 || got["count"] != float64(6) {
			t.Fatalf("elements count = %d (%v), want 6", len(elements), got["count"])
		}
		// In-viewport elements (5) come before belowFold (1).
		first := elements[0].(map[string]any)
		if first["id"] != "pwd" || first["type"] != "password" {
			t.Fatalf("first element = %+v, want password input first in viewport", first)
		}
		if _, leaked := first["value"]; leaked {
			t.Fatalf("password value leaked into snapshot: %+v", first)
		}
		for i, raw := range elements {
			el := raw.(map[string]any)
			if _, hasRef := el["ref"]; hasRef {
				t.Fatalf("element %d must not include injected ref: %+v", i, el)
			}
		}
		second := elements[1].(map[string]any)
		if second["id"] != "email" || second["label"] != "Work email" || second["value"] != "dev@example.com" {
			t.Fatalf("second element = %+v", second)
		}
		third := elements[2].(map[string]any)
		if third["checked"] != true {
			t.Fatalf("checkbox element = %+v", third)
		}
		fourth := elements[3].(map[string]any)
		if opts, _ := fourth["options"].([]any); len(opts) != 2 {
			t.Fatalf("select options = %+v", fourth)
		}
		fifth := elements[4].(map[string]any)
		if fifth["label"] != "Save Now" || fifth["disabled"] != true || fifth["role"] != "button" {
			t.Fatalf("button element = %+v", fifth)
		}
		last := elements[5].(map[string]any)
		if last["id"] != "more" || last["in_viewport"] != false || last["href"] != "https://example.com/more" {
			t.Fatalf("off-screen element should be sorted last: %+v", last)
		}

		vpOnly := runSnapshotFixture(t, fixture, map[string]any{"viewport_only": true})
		vpElements := vpOnly["elements"].([]any)
		if len(vpElements) != 5 {
			t.Fatalf("viewport_only elements = %d, want 5", len(vpElements))
		}
	})

	t.Run("enforces default 100 and max 120 element limits", func(t *testing.T) {
		fixture := helpers + `
const items = [];
for (let i = 0; i < 130; i++) {
  items.push(makeEl({ tag: 'button', attrs: { id: 'b' + i }, innerText: 'Btn ' + i }));
}
const window = {
  innerWidth: 1280, innerHeight: 800, scrollX: 0, scrollY: 0,
  location: { href: 'https://example.com/many' },
  getComputedStyle(el) { return el._style; },
};
const document = {
  title: 'Many',
  body: {},
  documentElement: { scrollHeight: 800 },
  querySelectorAll() { return items; },
  createTreeWalker() { return { currentNode: null, nextNode() { return false; } }; },
};
`
		def := runSnapshotFixture(t, fixture, map[string]any{})
		if def["count"] != float64(snapshotDefaultElements) || def["truncated"] != true {
			t.Fatalf("default snapshot count=%v truncated=%v, want 100/true", def["count"], def["truncated"])
		}
		clamped := runSnapshotFixture(t, fixture, map[string]any{"max_elements": float64(500)})
		if clamped["count"] != float64(snapshotMaxElements) || clamped["truncated"] != true {
			t.Fatalf("clamped snapshot count=%v truncated=%v, want 120/true", clamped["count"], clamped["truncated"])
		}
	})

	t.Run("enforces 12000 character text ceiling", func(t *testing.T) {
		fixture := helpers + `
const chunk = 'a'.repeat(500);
const textNodes = [];
for (let i = 0; i < 40; i++) {
  textNodes.push({ textContent: chunk, parentElement: { tagName: 'P', _style: { visibility: 'visible', display: 'block' } } });
}
const window = {
  innerWidth: 1280, innerHeight: 800, scrollX: 0, scrollY: 0,
  location: { href: 'https://example.com/long' },
  getComputedStyle(el) { return el._style; },
};
const document = {
  title: 'Long',
  body: {},
  documentElement: { scrollHeight: 800 },
  querySelectorAll() { return []; },
  createTreeWalker() {
    let idx = -1;
    return {
      currentNode: null,
      nextNode() {
        idx++;
        if (idx >= textNodes.length) return false;
        this.currentNode = textNodes[idx];
        return true;
      },
    };
  },
};
`
		got := runSnapshotFixture(t, fixture, map[string]any{})
		text, _ := got["text"].(string)
		if len(text) != snapshotMaxTextChars || got["truncated"] != true {
			t.Fatalf("long text len=%d truncated=%v, want %d/true", len(text), got["truncated"], snapshotMaxTextChars)
		}
	})

	t.Run("handles empty document without body or documentElement", func(t *testing.T) {
		fixture := helpers + `
const window = {
  innerWidth: 800, innerHeight: 600, scrollX: 0, scrollY: 0,
  location: { href: 'about:blank' },
  getComputedStyle() { return { visibility: 'visible', display: 'block', opacity: '1' }; },
};
const document = {
  title: '',
  body: null,
  documentElement: null,
  querySelectorAll() { return []; },
  createTreeWalker() { throw new Error('must not walk null root'); },
};
`
		got := runSnapshotFixture(t, fixture, map[string]any{})
		if got["success"] != true || got["text"] != "" || got["count"] != float64(0) || got["truncated"] != false {
			t.Fatalf("empty document snapshot = %+v", got)
		}
	})
}

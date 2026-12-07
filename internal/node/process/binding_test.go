package process

import "testing"

func TestCommandRedactor(t *testing.T) {
	t.Parallel()
	const secret = "fixture-token"
	for _, tc := range []struct {
		name, input, want string
		secrets           [][]byte
	}{
		{"longest match at every split", "a " + secret + " " + secret + " z", "a <redacted> <redacted> z", [][]byte{[]byte("fixture"), []byte(secret)}},
		{"short match at EOF", "a fixture", "a <redacted>", [][]byte{[]byte(secret), []byte("fixture")}},
		{"ordinary bytes and incomplete prefix at EOF", "a fixup café fixture-", "a fixup café fixture-", [][]byte{nil, []byte(secret)}},
		{"empty redactions", secret, secret, [][]byte{nil}},
		{"no binding redactions", secret, secret, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for split := 0; split <= len(tc.input); split++ {
				r := commandRedactor{secrets: tc.secrets}
				got := string(r.write([]byte(tc.input[:split]), false)) +
					string(r.write([]byte(tc.input[split:]), false)) +
					string(r.write(nil, true))
				if got != tc.want {
					t.Errorf("split at byte %d: got %q, want %q", split, got, tc.want)
				}
			}
		})
	}
}

func TestCommandRedactorDoesNotPublishPendingPrefix(t *testing.T) {
	t.Parallel()
	r := commandRedactor{secrets: [][]byte{[]byte("fixture"), []byte("fixture-token")}}
	for _, tc := range []struct{ in, want string }{
		{"before:fix", "before:"},
		{"ture", ""},
		{"-tok", ""},
		{"en:after", "<redacted>:after"},
	} {
		if got := string(r.write([]byte(tc.in), false)); got != tc.want {
			t.Fatalf("chunk %q: published %q, want %q", tc.in, got, tc.want)
		}
	}
}

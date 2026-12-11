package live

import "testing"

func TestSafePreviewBaseName(t *testing.T) {
	cases := map[string]string{
		"report:2026*final?.pdf": "report_2026_final_.pdf",
		"../../dir/spec.docx":    "spec.docx",
		`C:\tmp\a<b>c|d"e.xlsx`:  "a_b_c_d_e.xlsx",
		"bad\x00name\x1f.txt ":   "bad_name_.txt",
		"trailing.dots... ":      "trailing.dots",
		"":                       "document",
		".":                      "document",
		"..":                     "document",
		"///":                    "document",
		"   ...  ":               "document",
	}
	for input, want := range cases {
		if got := safePreviewBaseName(input); got != want {
			t.Errorf("safePreviewBaseName(%q) = %q, want %q", input, got, want)
		}
	}
}

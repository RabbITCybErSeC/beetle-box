package tui

import "testing"

func TestSafeText(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty"},
		{name: "printable", input: `café "箱" \ path`, want: `café "箱" \ path`},
		{name: "terminal escape", input: "name\x1b[31m", want: `name\x1b[31m`},
		{name: "line controls", input: "one\n\ttwo\r", want: `one\n\ttwo\r`},
		{name: "unicode controls", input: "name\u009b\u202e", want: `name\u009b\u202e`},
		{name: "malformed UTF-8", input: "name\x9b", want: "name\ufffd"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := safeText(test.input); got != test.want {
				t.Errorf("safeText(%q) = %q; want %q", test.input, got, test.want)
			}
		})
	}
}

package cli

import "testing"

func TestPrintableTextEscapesControlCharacters(t *testing.T) {
	cases := map[string]string{
		"plain/path.txt":  "plain/path.txt",
		"evil\x1b[2Jname": `evil\x1b[2Jname`,
		"tab\there":       `tab\x09here`,
		"del\x7f":         `del\x7f`,
		"résumé.pdf":      "résumé.pdf",
		"c1\u009bcontrol": `c1\x9bcontrol`,
	}
	for in, want := range cases {
		if got := printableText(in); got != want {
			t.Errorf("printableText(%q) = %q, want %q", in, got, want)
		}
	}
}

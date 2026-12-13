package env

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Entry
		errs ParseErrors
	}{
		{"simple", "A=1\nB=two\n", []Entry{{"A", "1", 1}, {"B", "two", 2}}, nil},
		{"blank lines and comments", "\n# comment\n  # indented\nA=1\n", []Entry{{"A", "1", 4}}, nil},
		{"export prefix", "export A=1\nexport\tB=2", []Entry{{"A", "1", 1}, {"B", "2", 2}}, nil},
		{"key named exported", "exported=1", []Entry{{"exported", "1", 1}}, nil},
		{"spaces around equals", "A = value  ", []Entry{{"A", "value", 1}}, nil},
		{"empty value", "A=\nB=   ", []Entry{{"A", "", 1}, {"B", "", 2}}, nil},
		{"inline comment", "A=1 # one\nB=x\t#tab", []Entry{{"A", "1", 1}, {"B", "x", 2}}, nil},
		{"hash without space is data", "A=a#b\nB=#c", []Entry{{"A", "a#b", 1}, {"B", "#c", 2}}, nil},
		{"empty value with comment", "A= # nothing", []Entry{{"A", "", 1}}, nil},
		{"single quotes are literal", `A='x\n $y # z'`, []Entry{{"A", `x\n $y # z`, 1}}, nil},
		{"double quote escapes", `A="a\nb\t\"c\" \\ \q"`, []Entry{{"A", "a\nb\t\"c\" \\ \\q", 1}}, nil},
		{"quoted then comment", `A="x" # c`, []Entry{{"A", "x", 1}}, nil},
		{
			"multi-line value keeps line numbers",
			"A=\"line1\nline2\"\nB=2\n",
			[]Entry{{"A", "line1\nline2", 1}, {"B", "2", 3}}, nil,
		},
		{"CRLF", "A=1\r\nB=\"2\"\r\n", []Entry{{"A", "1", 1}, {"B", "2", 2}}, nil},
		{"BOM", "\xef\xbb\xbfA=1", []Entry{{"A", "1", 1}}, nil},
		{"dotted and dashed keys", "a.b-c_D=1", []Entry{{"a.b-c_D", "1", 1}}, nil},
		{"duplicates are kept", "A=1\nA=2", []Entry{{"A", "1", 1}, {"A", "2", 2}}, nil},
		{
			"missing equals",
			"A=1\njust text\nB=2",
			[]Entry{{"A", "1", 1}, {"B", "2", 3}},
			ParseErrors{{2, "expected KEY=value"}},
		},
		{"invalid key", "1A=x", nil, ParseErrors{{1, `invalid key "1A"`}}},
		{
			"unterminated quote does not swallow the file",
			"A=\"open\nB=2\n",
			[]Entry{{"B", "2", 2}},
			ParseErrors{{1, `unterminated " quote`}},
		},
		{"text after quote", `A="x" y`, nil, ParseErrors{{1, "unexpected text after closing quote"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse([]byte(tt.in))
			assert.Equal(t, tt.want, got)
			if tt.errs == nil {
				require.NoError(t, err)
				return
			}
			var pe ParseErrors
			require.True(t, errors.As(err, &pe), "want ParseErrors, got %v", err)
			assert.Equal(t, tt.errs, pe)
		})
	}
}

package saved

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resolve(t *testing.T, tmpl string, values map[string]string) Resolved {
	t.Helper()
	p, err := Parse(tmpl)
	require.NoError(t, err)
	r, err := p.Resolve(values)
	require.NoError(t, err)
	return r
}

// TestInjectionValuesStayLiteral is PLAN §5.6's injection test. Each nasty
// value is written to a file by printf through every context a placeholder
// may sit in (unquoted, double quotes, inside $(...)). The file must hold
// exactly the value, and nothing else may appear in the temp dir: no
// "pwned" file from a command the value tried to run.
func TestInjectionValuesStayLiteral(t *testing.T) {
	dir := t.TempDir()
	// Files for a glob to match, so unwanted expansion would show.
	for _, name := range []string{"a.txt", "b.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	pwned := filepath.Join(dir, "pwned")

	values := map[string]string{
		"quote breakout":    "'; touch " + pwned + "; '",
		"double breakout":   `"; touch ` + pwned + `; "`,
		"command subst":     "$(touch " + pwned + ")",
		"backticks":         "`touch " + pwned + "`",
		"semicolon":         "x; touch " + pwned,
		"newline":           "x\ntouch " + pwned,
		"glob":              filepath.Join(dir, "*.txt"),
		"variables":         "$HOME ${PATH} $1 $0",
		"spaces and tabs":   "  a \t b  ",
		"leading dash":      "-n",
		"backslashes":       `\\ \n \' \"`,
		"empty":             "",
		"positional braces": "${1}",
	}
	templates := map[string]string{
		"unquoted":      `printf '%s' {v} > "$OUT"`,
		"double quoted": `printf '%s' "{v}" > "$OUT"`,
		"in a word":     `printf '%s' x{v}y > "$OUT"`,
		"in $()":        `printf '%s' "$(printf '%s' {v})" > "$OUT"`,
	}

	for tname, tmpl := range templates {
		for vname, v := range values {
			t.Run(tname+"/"+vname, func(t *testing.T) {
				out := filepath.Join(dir, "out")
				t.Setenv("OUT", out)
				r := resolve(t, tmpl, map[string]string{"v": v})

				code, err := Exec(context.Background(), r, Stdio{In: strings.NewReader(""), Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
				require.NoError(t, err)
				require.Equal(t, 0, code)

				got, err := os.ReadFile(out)
				require.NoError(t, err)
				want := v
				switch tname {
				case "in a word":
					want = "x" + v + "y"
				case "in $()":
					// $(...) drops trailing newlines; that is the shell's rule,
					// not a change in the value.
					want = strings.TrimRight(v, "\n")
				}
				assert.Equal(t, want, string(got))
				assert.NoFileExists(t, pwned)
				require.NoError(t, os.Remove(out))
			})
		}
	}

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"a.txt", "b.txt"}, names, "nothing extra may be created")
}

func TestExecReturnsExitStatus(t *testing.T) {
	r := resolve(t, "exit {code}", map[string]string{"code": "7"})
	code, err := Exec(context.Background(), r, Stdio{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
	require.NoError(t, err)
	assert.Equal(t, 7, code)

	r = resolve(t, `kill -TERM $$`, nil)
	code, err = Exec(context.Background(), r, Stdio{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
	require.NoError(t, err)
	assert.Equal(t, 128+15, code, "killed by SIGTERM")
}

func TestExecAttachesStdio(t *testing.T) {
	r := resolve(t, `read line; echo "got $line"; echo oops >&2`, nil)
	var out, errb bytes.Buffer
	code, err := Exec(context.Background(), r, Stdio{In: strings.NewReader("hello\n"), Out: &out, Err: &errb})
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	assert.Equal(t, "got hello\n", out.String())
	assert.Equal(t, "oops\n", errb.String())
}

func TestCaptureTruncates(t *testing.T) {
	r := resolve(t, `head -c {n} /dev/zero | tr '\0' a; echo err >&2; exit 3`, map[string]string{"n": "100"})
	c, err := Capture(context.Background(), r, strings.NewReader(""), 10)
	require.NoError(t, err)
	assert.Equal(t, 3, c.ExitCode)
	assert.Equal(t, "aaaaaaaaaa", c.Stdout)
	assert.True(t, c.StdoutTruncated)
	assert.Equal(t, "err\n", c.Stderr)
	assert.False(t, c.StderrTruncated)
}

func TestCapBuffer(t *testing.T) {
	b := &capBuffer{max: 4}
	n, err := b.Write([]byte("ab"))
	assert.Equal(t, 2, n)
	require.NoError(t, err)
	_, _ = b.Write([]byte("cdef"))
	_, _ = b.Write([]byte("g"))
	assert.Equal(t, "abcd", b.buf.String())
	assert.True(t, b.truncated)
}

// TestValuesSurviveFunctionsAndSet: inside a function or after `set --`,
// $1 means something else; the placeholder must still be the value.
func TestValuesSurviveFunctionsAndSet(t *testing.T) {
	for name, tmpl := range map[string]string{
		"function":      `f() { printf '[%s]' {x}; }; f`,
		"function args": `f() { printf '[%s]' "{x}" "$1"; }; f other`,
		"set --":        `set -- a; printf '[%s]' {x}`,
		"shift":         `shift; printf '[%s]' {x}`,
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			r := resolve(t, tmpl, map[string]string{"x": "/tmp/x y"})
			code, err := Exec(context.Background(), r, Stdio{Out: &out, Err: &bytes.Buffer{}})
			require.NoError(t, err)
			require.Equal(t, 0, code)
			want := "[/tmp/x y]"
			if name == "function args" {
				want = "[/tmp/x y][other]"
			}
			assert.Equal(t, want, out.String())
		})
	}
}

// TestScriptStartingWithDash: without "--", sh would read a script that
// starts with "-" or "+" as its own options (-n: run nothing) and exit 0.
func TestScriptStartingWithDash(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"-twtest", "+twtest"} {
		script := "#!/bin/sh\nprintf '%s ran:%s' \"${0##*/}\" \"$*\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700))
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	cases := []struct {
		tmpl   string
		values map[string]string
		want   string
	}{
		{"-twtest", nil, "-twtest ran:"},
		{"+twtest", nil, "+twtest ran:"},
		{"-twtest {v}", map[string]string{"v": "a b"}, "-twtest ran:a b"},
	}
	for _, tc := range cases {
		t.Run(tc.tmpl, func(t *testing.T) {
			var out, errb bytes.Buffer
			r := resolve(t, tc.tmpl, tc.values)
			code, err := Exec(context.Background(), r, Stdio{Out: &out, Err: &errb})
			require.NoError(t, err)
			require.Equal(t, 0, code, errb.String())
			assert.Equal(t, tc.want, out.String(), "the script ran as a command")
		})
	}
}

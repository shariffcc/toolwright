package saved

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidName(t *testing.T) {
	for _, ok := range []string{"deploy", "db-backup", "a_b", "X1", "-x"} {
		assert.NoError(t, ValidName(ok), ok)
	}
	for _, bad := range []string{"", "a b", "a.b", "a/b", "ünï", "a=b", string(make([]byte, MaxNameLen+1))} {
		err := ValidName(bad)
		assert.Error(t, err, bad)
		assert.True(t, IsUsage(err), bad)
	}
}

// TestParseScript is the quote-state scanner's table: each template and
// the sh -c script it must produce. Unquoted placeholders become "${N}",
// placeholders inside double quotes become ${N}.
func TestParseScript(t *testing.T) {
	cases := []struct {
		name, tmpl, script string
		params             []string
	}{
		{"unquoted", "echo {msg}", `echo "${__tw_1}"`, []string{"msg"}},
		{"double quoted", `echo "hi {who}!"`, `echo "hi ${__tw_1}!"`, []string{"who"}},
		{"same name twice", "cp {f} {f}.bak", `cp "${__tw_1}" "${__tw_1}".bak`, []string{"f"}},
		{"order of first use", "x {b} {a} {b}", `x "${__tw_1}" "${__tw_2}" "${__tw_1}"`, []string{"b", "a"}},
		{"default", "ping -c {n:3} {host}", `ping -c "${__tw_1}" "${__tw_2}"`, []string{"n", "host"}},
		{"inside a word", "--host={h}:22", `--host="${__tw_1}":22`, []string{"h"}},
		{"ten params use braces", "e {a}{b}{c}{d}{e}{f}{g}{h}{i}{j}",
			`e "${__tw_1}""${__tw_2}""${__tw_3}""${__tw_4}""${__tw_5}""${__tw_6}""${__tw_7}""${__tw_8}""${__tw_9}""${__tw_10}"`,
			[]string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}},
		{"shell variable is not a placeholder", "echo ${HOME} {x}", `echo ${HOME} "${__tw_1}"`, []string{"x"}},
		{"find {} is not a placeholder", `find . -name {pat} -exec rm {} \;`, `find . -name "${__tw_1}" -exec rm {} \;`, []string{"pat"}},
		{"brace expansion is not a placeholder", "echo {a,b} {1..3}", "echo {a,b} {1..3}", nil},
		{"go template is not a placeholder", `docker ps --format '{{.Names}}' -f name={{name}}`, `docker ps --format '{{.Names}}' -f name={{name}}`, nil},
		{"escaped brace is literal", `echo \{x} {y}`, `echo \{x} "${__tw_1}"`, []string{"y"}},
		{"single quotes without placeholder", `ssh {host} 'cd app && git pull'`, `ssh "${__tw_1}" 'cd app && git pull'`, []string{"host"}},
		{"apostrophe in double quotes", `echo "it's {x}"`, `echo "it's ${__tw_1}"`, []string{"x"}},
		{"escaped quote in double quotes", `echo "a \" {x} \" b"`, `echo "a \" ${__tw_1} \" b"`, []string{"x"}},
		{"escaped single quote outside", `echo it\'s {x}`, `echo it\'s "${__tw_1}"`, []string{"x"}},
		{"command substitution is unquoted again", `echo "$(basename {p})"`, `echo "$(basename "${__tw_1}")"`, []string{"p"}},
		{"double quotes inside $()", `echo "$(echo "{p}")"`, `echo "$(echo "${__tw_1}")"`, []string{"p"}},
		{"nested $()", `echo $(dirname $(readlink {p}))`, `echo $(dirname $(readlink "${__tw_1}"))`, []string{"p"}},
		{"subshell parens", `(cd {d} && ls) | wc -l`, `(cd "${__tw_1}" && ls) | wc -l`, []string{"d"}},
		{"comment is left alone", "ls {dir} # see {later}", `ls "${__tw_1}" # see {later}`, []string{"dir"}},
		{"hash inside a word is not a comment", "echo a#{x}", `echo a#"${__tw_1}"`, []string{"x"}},
		{"special parameters", `echo $# $$ {x}`, `echo $# $$ "${__tw_1}"`, []string{"x"}},
		{"arithmetic without placeholders", `echo $((1<<2)) {x}`, `echo $((1<<2)) "${__tw_1}"`, []string{"x"}},
		{"here-string", `cat <<< {x}`, `cat <<< "${__tw_1}"`, []string{"x"}},
		{"utf-8 text", `echo "héllo {wer}" ünï`, `echo "héllo ${__tw_1}" ünï`, []string{"wer"}},
		{"single [ is fine", `[ {n} -gt 1 ] && echo big`, `[ "${__tw_1}" -gt 1 ] && echo big`, []string{"n"}},
		{"words starting like let", "letter {x}", `letter "${__tw_1}"`, []string{"x"}},
		{"hash after $() is not a comment", "echo $(pwd)#{x}", `echo $(pwd)#"${__tw_1}"`, []string{"x"}},
		{"hash after $(()) is not a comment", "echo $((1))#{x}", `echo $((1))#"${__tw_1}"`, []string{"x"}},
		{"hash after an escaped blank is not a comment", `echo a\ #{x}`, `echo a\ #"${__tw_1}"`, []string{"x"}},
		{"quote after $()# is a real quote", `echo $(pwd)#'a b' {x}`, `echo $(pwd)#'a b' "${__tw_1}"`, []string{"x"}},
		{"hash after a subshell is a comment", "(ls) #{x}", "(ls) #{x}", nil},
		{"awk braces with spaces", `awk '{ print $1 }' {file}`, `awk '{ print $1 }' "${__tw_1}"`, []string{"file"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := Parse(tc.tmpl)
			require.NoError(t, err)
			assert.Equal(t, tc.script, tmpl.body())
			var names []string
			for _, p := range tmpl.Params {
				names = append(names, p.Name)
			}
			assert.Equal(t, tc.params, names)
		})
	}
}

// TestParseRefusesUnsafePlaceholders covers every place where "${N}" would
// not reach the command as the literal value.
func TestParseRefusesUnsafePlaceholders(t *testing.T) {
	cases := map[string]string{
		"single quotes":                         `ssh {host} 'cd {dir} && git pull'`,
		"single quotes, json-ish":               `jq '{name:.name}' f.json`,
		"single quotes after a word":            `echo foo'{x}'`,
		"single quotes in $()":                  `echo "$(echo '{x}')"`,
		"ansi-c quotes":                         `echo $'a {x} b'`,
		"anything after ansi-c quotes":          `echo $'it\'s' {x}`,
		"backticks":                             "echo `basename {p}`",
		"backticks in double quotes":            "echo \"`basename {p}`\"",
		"parameter expansion":                   `echo ${v:-{x}}`,
		"arithmetic":                            `echo $(( {n} + 1 ))`,
		"heredoc":                               "cat <<EOF\n{x}\nEOF",
		"case inside $()":                       `echo "$(case a in a) echo {x};; esac)"`,
		"bash [[ ]]":                            `[[ {n} -gt 1 ]] && echo big`,
		"bash (( ))":                            `(( {n} > 1 )) && echo big`,
		"bash let":                              `let x={n}+1; echo $x`,
		"bash $[ ]":                             `echo $[1+1] {n}`,
		"single quote hidden by a fake comment": `echo $(pwd)#'{x}'`,
		"conflicting defaults":                  `echo {a:1} {a:2}`,
		"unterminated single quote":             `echo 'abc {x}`,
		"unterminated double quote":             `echo "abc {x}`,
		"unterminated backtick":                 "echo `abc",
		"unterminated command sub":              `echo $(abc {x}`,
		"empty":                                 "   ",
		"nul byte":                              "echo a\x00b",
		"single-quoted awk placeholder":         `awk '{print}' {f}`,
	}
	for name, tmpl := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tmpl)
			require.Error(t, err)
			assert.True(t, IsUsage(err), err)
		})
	}
}

func TestSingleQuoteRefusalExplains(t *testing.T) {
	_, err := Parse(`ssh {host} 'cd {dir} && git pull'`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "{dir} is inside single quotes")
	assert.Contains(t, err.Error(), "double quotes")
}

func TestParseKeepsSameDefault(t *testing.T) {
	tmpl, err := Parse("echo {a:1} {a} {a:1}")
	require.NoError(t, err)
	require.Len(t, tmpl.Params, 1)
	assert.Equal(t, Param{Name: "a", Default: "1", HasDefault: true}, tmpl.Params[0])
}

func TestResolve(t *testing.T) {
	tmpl, err := Parse(`ssh {host} "cd {dir:app} && ls" {flag:}`)
	require.NoError(t, err)

	r, err := tmpl.Resolve(map[string]string{"host": "prod"})
	require.NoError(t, err)
	assert.Equal(t, []string{"prod", "app", ""}, r.Args)
	assert.Equal(t, "__tw_1=\"${1}\"; __tw_2=\"${2}\"; __tw_3=\"${3}\"\n"+
		`ssh "${__tw_1}" "cd ${__tw_2} && ls" "${__tw_3}"`, r.Script)
	assert.Equal(t, `ssh prod "cd app && ls" ''`, r.Display)

	r, err = tmpl.Resolve(map[string]string{"host": "a b", "dir": `x"$y`})
	require.NoError(t, err)
	assert.Equal(t, `ssh 'a b' "cd x\"\$y && ls" ''`, r.Display)

	_, err = tmpl.Resolve(nil)
	var missing *MissingError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, []string{"host"}, missing.Names)
	assert.Contains(t, err.Error(), "host=...")
	assert.True(t, IsUsage(err))

	_, err = tmpl.Resolve(map[string]string{"host": "x", "nope": "1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "this command takes: host, dir, flag")

	_, err = tmpl.Resolve(map[string]string{"host": "a\x00b"})
	assert.True(t, IsUsage(err))
}

func TestParseValues(t *testing.T) {
	v, err := ParseValues([]string{"a=1", "b=x=y", "c="})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"a": "1", "b": "x=y", "c": ""}, v)

	for _, bad := range [][]string{{"a"}, {"=1"}, {"a=1", "a=2"}} {
		_, err := ParseValues(bad)
		assert.True(t, IsUsage(err), bad)
	}
}

func TestQuote(t *testing.T) {
	assert.Equal(t, "prod.example.com", Quote("prod.example.com"))
	assert.Equal(t, `'a b'`, Quote("a b"))
	assert.Equal(t, `''`, Quote(""))
	assert.Equal(t, `''\''; touch x; '\'''`, Quote("'; touch x; '"))
}

func TestScriptPrefix(t *testing.T) {
	tmpl, err := Parse("ls -la")
	require.NoError(t, err)
	assert.Equal(t, "ls -la", tmpl.Script(), "no placeholders, no prefix")

	tmpl, err = Parse(`cp {a} "{b}"`)
	require.NoError(t, err)
	assert.Equal(t, "__tw_1=\"${1}\"; __tw_2=\"${2}\"\n"+`cp "${__tw_1}" "${__tw_2}"`, tmpl.Script())
}

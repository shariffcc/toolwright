// Package saved stores named command templates (`tw save`), resolves their
// placeholders into a safe `sh -c` invocation (`tw run`) and lists or
// removes them (`tw saved`).
//
// The safety rule: a value given to `tw run` is never parsed by the shell.
// tw never pastes a value into the command text. The values travel as
// separate arguments, sh -c -- '<script>' tw <value1> <value2>…, the
// script copies them into variables first (__tw_1="$1"…), and each
// placeholder becomes "${__tw_1}"…. The shell expands a variable to
// exactly the value, without parsing it again. For that to hold,
// tw must know whether each placeholder sits outside quotes, inside double
// quotes or somewhere it cannot be made safe (single quotes, backticks…).
// That is what the scanner in this file works out.
package saved

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// UsageError is a problem with what the user typed: a bad template, a bad
// name or a missing value. The CLI reports it as a usage error (exit 2).
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usagef(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// MaxNameLen bounds a saved command's name.
const MaxNameLen = 64

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ValidName checks a saved command's name: letters, digits, '-' and '_'.
// These are exactly the characters TOML allows in a bare key, so the name
// can be written as [commands.<name>] without quoting.
func ValidName(name string) error {
	switch {
	case name == "":
		return usagef("the name is empty")
	case len(name) > MaxNameLen:
		return usagef("the name is longer than %d characters", MaxNameLen)
	case !validName.MatchString(name):
		return usagef("invalid name %q: use letters, digits, '-' and '_'", name)
	}
	return nil
}

// Param is one distinct placeholder of a template.
type Param struct {
	Name       string `json:"name"`
	Default    string `json:"default,omitempty"`
	HasDefault bool   `json:"has_default"`
}

// segment is a piece of the template: literal text, or a reference to a
// placeholder (index into Template.Params).
type segment struct {
	text   string
	param  int  // -1 for literal text
	quoted bool // the placeholder sits inside double quotes
}

// Template is a parsed command template.
type Template struct {
	Raw    string
	Params []Param // in order of first appearance; Params[i] is $i+1, kept in __tw_<i+1>
	segs   []segment
}

// placeholder matches {name} or {name:default} at the start of a string.
// The name starts with a letter or '_', so {} (find -exec), {1..3},
// {a,b} and {.Names} (docker --format) are never placeholders.
var placeholder = regexp.MustCompile(`^\{([A-Za-z_][A-Za-z0-9_-]*)(?::([^}\n]*))?\}`)

// frame kinds of the scanner's stack. The innermost frame decides how a
// placeholder found there is written.
type frame int

const (
	frameTop    frame = iota // unquoted shell text
	frameDouble              // "..."
	frameCmdSub              // $( ... ): unquoted again, even inside "..."
	frameParen               // ( ... ) inside unquoted text, to find the ")" that ends $(
	frameParam               // ${ ... }
	frameArith               // $(( ... ))
)

// scanner walks a template once, byte by byte. Every character it treats
// specially is ASCII, so walking bytes is safe for UTF-8 text.
type scanner struct {
	src   string
	i     int
	stack []frame
	lit   strings.Builder // literal text since the last placeholder
	t     *Template

	// After any of these, tw can no longer be sure how the shell reads the
	// rest of the template, so a placeholder after them is refused.
	heredoc bool // a "<<" heredoc: its body is not parsed like a command
	ansi    bool // a $'...' string: dash and bash disagree on where it ends
	caseCmd bool // "case" inside $(...): its "pat)" lines unbalance ")"
	// [[ ]], (( )), let and $[ ]: when /bin/sh is bash, these evaluate a
	// value as arithmetic, which can run commands (a[$(cmd)]).
	bashArith bool

	// contAt is the position right after a construct that does not end
	// the current word: an escaped character (\) or the ")" of $(...) or
	// $((...)). A "#" or keyword there is inside a word, as the shell
	// sees it, even though the byte before it is ")" or a blank.
	contAt int
}

// Parse scans a template, finds its placeholders and checks that each one
// sits where its variable keeps the value literal. It is run by
// `tw save` and again by `tw run`, since commands.toml can be edited by
// hand.
func Parse(raw string) (Template, error) {
	if strings.TrimSpace(raw) == "" {
		return Template{}, usagef("the command is empty")
	}
	if strings.IndexByte(raw, 0) >= 0 {
		return Template{}, usagef("the command contains a NUL byte")
	}
	t := Template{Raw: raw}
	s := &scanner{src: raw, stack: []frame{frameTop}, t: &t, contAt: -1}
	if err := s.run(); err != nil {
		return Template{}, err
	}
	s.flush()
	return t, nil
}

func (s *scanner) top() frame { return s.stack[len(s.stack)-1] }

func (s *scanner) push(f frame) { s.stack = append(s.stack, f) }

func (s *scanner) pop() {
	if len(s.stack) > 1 {
		s.stack = s.stack[:len(s.stack)-1]
	}
}

// has reports whether frame f is anywhere on the stack.
func (s *scanner) has(f frame) bool { return slices.Contains(s.stack, f) }

func (s *scanner) peek(off int) byte {
	if s.i+off < len(s.src) {
		return s.src[s.i+off]
	}
	return 0
}

// emit copies n bytes of literal text.
func (s *scanner) emit(n int) {
	end := min(s.i+n, len(s.src))
	s.lit.WriteString(s.src[s.i:end])
	s.i = end
}

func (s *scanner) flush() {
	if s.lit.Len() > 0 {
		s.t.segs = append(s.t.segs, segment{text: s.lit.String(), param: -1})
		s.lit.Reset()
	}
}

func (s *scanner) run() error {
	for s.i < len(s.src) {
		var err error
		if s.top() == frameDouble {
			err = s.stepDouble()
		} else {
			err = s.stepUnquoted()
		}
		if err != nil {
			return err
		}
	}
	switch s.top() {
	case frameDouble:
		return usagef("the command has an unterminated double quote")
	case frameCmdSub, frameArith:
		return usagef("the command has an unterminated $(")
	case frameParam:
		return usagef("the command has an unterminated ${")
	}
	return nil
}

// stepUnquoted handles one token in unquoted text: the top level and the
// inside of $(...), ${...}, $((...)) and (...).
func (s *scanner) stepUnquoted() error {
	c := s.src[s.i]
	if s.atWordStart() && (s.isWord("[[") || s.isWord("let") || strings.HasPrefix(s.src[s.i:], "((")) {
		s.bashArith = true // only noted; the text is consumed below as usual
	}
	switch {
	case c == '\\':
		// A backslash quotes the next character, including a newline
		// (line continuation) and '{': write \{name} for a literal {name}.
		// The word goes on after it ("a\ #b" is one word).
		s.emit(2)
		s.contAt = s.i
	case c == '\'':
		return s.singleQuoted()
	case c == '"':
		s.emit(1)
		s.push(frameDouble)
	case c == '`':
		return s.backticks()
	case c == '$':
		return s.dollar()
	case c == '#' && s.atWordStart():
		s.comment()
	case c == '<' && s.peek(1) == '<' && s.peek(2) == '<':
		s.emit(3) // bash here-string: an ordinary word follows
	case c == '<' && s.peek(1) == '<' && s.top() != frameArith:
		s.heredoc = true
		s.emit(2)
	case c == '(':
		s.emit(1)
		s.push(frameParen)
	case c == ')':
		return s.closeParen()
	case c == '}' && s.top() == frameParam:
		s.emit(1)
		s.pop()
	case c == '{':
		return s.maybePlaceholder()
	case s.atWordStart() && s.isWord("case") && (s.has(frameCmdSub) || s.has(frameParen)):
		s.caseCmd = true
		s.emit(4)
	default:
		s.emit(1)
	}
	return nil
}

// stepDouble handles one token inside double quotes, where only \, $, `
// and the closing " are special.
func (s *scanner) stepDouble() error {
	switch s.src[s.i] {
	case '\\':
		s.emit(2)
	case '"':
		s.emit(1)
		s.pop()
	case '`':
		return s.backticks()
	case '$':
		return s.dollar()
	case '{':
		return s.maybePlaceholder()
	default:
		s.emit(1)
	}
	return nil
}

// closeParen ends a (...) group, $(...) or $((...)).
func (s *scanner) closeParen() error {
	switch s.top() {
	case frameParen:
		s.emit(1)
		s.pop()
	case frameCmdSub:
		// "$(...)" is part of a word: "$(pwd)#x" is one word, not a comment.
		s.emit(1)
		s.pop()
		s.contAt = s.i
	case frameArith:
		if s.peek(1) == ')' {
			s.emit(2)
			s.pop()
			s.contAt = s.i
		} else {
			s.emit(1)
		}
	default:
		s.emit(1) // a stray ")": the shell reports it, not tw
	}
	return nil
}

// dollar handles '$' and what follows: ${, $((, $(, $' or a plain $.
func (s *scanner) dollar() error {
	switch s.peek(1) {
	case '{':
		s.emit(2)
		s.push(frameParam)
	case '(':
		if s.peek(2) == '(' {
			s.emit(3)
			s.push(frameArith)
		} else {
			s.emit(2)
			s.push(frameCmdSub)
		}
	case '[':
		// $[ ... ] is bash's old arithmetic syntax.
		s.bashArith = true
		s.emit(2)
	case '\'':
		if s.top() == frameDouble {
			s.emit(1) // "$'" inside double quotes is a $ and a quote character
			return nil
		}
		return s.ansiQuoted()
	default:
		s.emit(1)
	}
	return nil
}

// singleQuoted consumes '...'. Nothing inside is special, not even a
// backslash, so "${1}" there would reach the command as the four
// characters $, {, 1, }: a placeholder there is refused.
func (s *scanner) singleQuoted() error {
	end := strings.IndexByte(s.src[s.i+1:], '\'')
	if end < 0 {
		return usagef("the command has an unterminated single quote")
	}
	body := s.src[s.i+1 : s.i+1+end]
	if name := findPlaceholder(body); name != "" {
		return usagef("placeholder {%s} is inside single quotes, where the shell would not expand it: "+
			"use double quotes around it instead (if it is not a placeholder, add a space after '{', e.g. '{ %s }')",
			name, name)
	}
	s.emit(end + 2)
	return nil
}

// ansiQuoted consumes $'...' (bash, zsh, ksh). Inside, \' does not end
// the string. Debian's /bin/sh is dash, which may read $' as a $ followed
// by an ordinary single quote, where \' does end it. tw cannot know which
// reading applies, so after a $'...' it refuses every later placeholder.
func (s *scanner) ansiQuoted() error {
	s.ansi = true
	j := s.i + 2
	for j < len(s.src) && s.src[j] != '\'' {
		if s.src[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(s.src) {
		return usagef("the command has an unterminated $' quote")
	}
	if name := findPlaceholder(s.src[s.i+2 : j]); name != "" {
		return usagef("placeholder {%s} is inside a $'...' string, where the shell would not expand it", name)
	}
	s.emit(j + 1 - s.i)
	return nil
}

// backticks consumes `...`. The shell finds the closing backtick before it
// looks at quotes inside, and the quoting rules in between are
// surprising, so a placeholder there is refused.
func (s *scanner) backticks() error {
	j := s.i + 1
	for j < len(s.src) && s.src[j] != '`' {
		if s.src[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(s.src) {
		return usagef("the command has an unterminated backtick")
	}
	if name := findPlaceholder(s.src[s.i+1 : j]); name != "" {
		return usagef("placeholder {%s} is inside backticks: use $(...) instead", name)
	}
	s.emit(j + 1 - s.i)
	return nil
}

// comment consumes "# ..." up to the end of the line. Placeholders in a
// comment are left as they are and are not asked for.
func (s *scanner) comment() {
	end := strings.IndexByte(s.src[s.i:], '\n')
	if end < 0 {
		end = len(s.src) - s.i
	}
	s.emit(end)
}

// atWordStart reports whether the current byte starts a shell word.
func (s *scanner) atWordStart() bool {
	if s.i == 0 {
		return true
	}
	if s.i == s.contAt {
		return false
	}
	return strings.IndexByte(" \t\n;&|()<>", s.src[s.i-1]) >= 0
}

// isWord reports whether the text at the cursor is word w, followed by a
// blank or the end.
func (s *scanner) isWord(w string) bool {
	if !strings.HasPrefix(s.src[s.i:], w) {
		return false
	}
	next := s.peek(len(w))
	return next == 0 || next == ' ' || next == '\t' || next == '\n'
}

// maybePlaceholder handles '{': a placeholder, or an ordinary brace.
func (s *scanner) maybePlaceholder() error {
	// "{{name}}" (Go and Jinja templates) is never a placeholder.
	if s.i > 0 && s.src[s.i-1] == '{' {
		s.emit(1)
		return nil
	}
	m := placeholder.FindStringSubmatchIndex(s.src[s.i:])
	if m == nil {
		s.emit(1)
		return nil
	}
	name := s.src[s.i+m[2] : s.i+m[3]]
	hasDefault := m[4] >= 0
	def := ""
	if hasDefault {
		def = s.src[s.i+m[4] : s.i+m[5]]
	}

	switch {
	case s.heredoc:
		return usagef("placeholder {%s} comes after a << heredoc; tw cannot keep values literal there", name)
	case s.ansi:
		return usagef("placeholder {%s} comes after a $'...' string; tw cannot be sure how /bin/sh reads it", name)
	case s.bashArith:
		return usagef("placeholder {%s} comes after [[, ((, let or $[, where bash would evaluate the value as arithmetic", name)
	case s.caseCmd:
		return usagef("placeholder {%s} comes after a case statement inside $(...); tw cannot follow its quoting", name)
	case s.has(frameParam):
		return usagef("placeholder {%s} is inside ${...}; put it outside", name)
	case s.has(frameArith):
		return usagef("placeholder {%s} is inside $((...)), where the shell would evaluate the value", name)
	}

	idx, err := s.t.addParam(name, def, hasDefault)
	if err != nil {
		return err
	}
	s.flush()
	s.t.segs = append(s.t.segs, segment{param: idx, quoted: s.top() == frameDouble})
	s.i += m[1]
	return nil
}

// addParam records a placeholder and returns its index. The same name used
// twice refers to the same value.
func (t *Template) addParam(name, def string, hasDefault bool) (int, error) {
	for i, p := range t.Params {
		if p.Name != name {
			continue
		}
		if hasDefault && p.HasDefault && p.Default != def {
			return 0, usagef("placeholder {%s} has two different defaults (%q and %q)", name, p.Default, def)
		}
		if hasDefault && !p.HasDefault {
			t.Params[i].Default, t.Params[i].HasDefault = def, true
		}
		return i, nil
	}
	t.Params = append(t.Params, Param{Name: name, Default: def, HasDefault: hasDefault})
	return len(t.Params) - 1, nil
}

// findPlaceholder returns the name of the first placeholder in text that
// has no shell meaning of its own, or "".
func findPlaceholder(text string) string {
	for i := 0; i < len(text); i++ {
		if text[i] != '{' || (i > 0 && (text[i-1] == '$' || text[i-1] == '{')) {
			continue
		}
		if m := placeholder.FindStringSubmatch(text[i:]); m != nil {
			return m[1]
		}
	}
	return ""
}

// Script returns the text given to sh -c. It starts by copying the
// positional parameters into variables (__tw_1="$1"; __tw_2="$2"…), then
// comes the template with each placeholder replaced by its variable:
// "${__tw_N}" outside quotes (quoted, so the value is not split into words
// or globbed) and ${__tw_N} inside double quotes, which the surrounding
// quotes protect.
//
// Why not "$1" directly? Inside a shell function, or after `set --` or
// `shift`, $1 means something else: in `f() { rm -rf {dir}/cache; }; f`
// it would be f's (empty) first argument and the command would become
// rm -rf /cache. A variable keeps its value everywhere in the script.
func (t Template) Script() string {
	if len(t.Params) == 0 {
		return t.body()
	}
	var b strings.Builder
	for i := range t.Params {
		if i > 0 {
			b.WriteString("; ")
		}
		n := strconv.Itoa(i + 1)
		b.WriteString(varName(i) + `="${` + n + `}"`)
	}
	b.WriteString("\n")
	b.WriteString(t.body())
	return b.String()
}

// varName is the shell variable that holds placeholder i's value.
func varName(i int) string { return "__tw_" + strconv.Itoa(i+1) }

// body is the template with placeholders replaced by their variables.
func (t Template) body() string {
	var b strings.Builder
	for _, sg := range t.segs {
		if sg.param < 0 {
			b.WriteString(sg.text)
			continue
		}
		ref := "${" + varName(sg.param) + "}"
		if !sg.quoted {
			ref = `"` + ref + `"`
		}
		b.WriteString(ref)
	}
	return b.String()
}

// MissingError lists placeholders that have no value and no default.
type MissingError struct{ Names []string }

func (e *MissingError) Error() string {
	needed := make([]string, len(e.Names))
	for i, n := range e.Names {
		needed[i] = n + "=..."
	}
	return "missing value(s): " + strings.Join(needed, " ")
}

// Resolved is a template with its values: what tw run executes.
type Resolved struct {
	// Script and Args are what runs: sh -c Script tw Args...
	Script string   `json:"script"`
	Args   []string `json:"args"`
	// Display is the command as a person would type it, with each value
	// shell-quoted. It is only shown, never run.
	Display string `json:"command"`
}

// Resolve fills in the placeholders. values come from key=value
// arguments; a name that is not a placeholder is a usage error, and so is
// a placeholder without a value or default (a *MissingError, which is also
// a usage error).
func (t Template) Resolve(values map[string]string) (Resolved, error) {
	known := make(map[string]bool, len(t.Params))
	for _, p := range t.Params {
		known[p.Name] = true
	}
	for k, v := range values {
		if !known[k] {
			return Resolved{}, usagef("unknown placeholder %q (this command takes: %s)", k, t.paramList())
		}
		if strings.IndexByte(v, 0) >= 0 {
			return Resolved{}, usagef("the value of %s contains a NUL byte", k)
		}
	}

	args := make([]string, len(t.Params))
	var missing []string
	for i, p := range t.Params {
		v, ok := values[p.Name]
		switch {
		case ok:
			args[i] = v
		case p.HasDefault:
			args[i] = p.Default
		default:
			missing = append(missing, p.Name)
		}
	}
	if len(missing) > 0 {
		return Resolved{}, &MissingError{Names: missing}
	}

	var disp strings.Builder
	for _, sg := range t.segs {
		switch {
		case sg.param < 0:
			disp.WriteString(sg.text)
		case sg.quoted:
			disp.WriteString(escapeDouble(args[sg.param]))
		default:
			disp.WriteString(Quote(args[sg.param]))
		}
	}
	return Resolved{Script: t.Script(), Args: args, Display: disp.String()}, nil
}

func (t Template) paramList() string {
	if len(t.Params) == 0 {
		return "no placeholders"
	}
	names := make([]string, len(t.Params))
	for i, p := range t.Params {
		names[i] = p.Name
	}
	return strings.Join(names, ", ")
}

// ParseValues turns key=value arguments into a map. A key given twice is
// a usage error.
func ParseValues(args []string) (map[string]string, error) {
	values := make(map[string]string, len(args))
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return nil, usagef("%q is not key=value", a)
		}
		if _, dup := values[k]; dup {
			return nil, usagef("%s is given twice", k)
		}
		values[k] = v
	}
	return values, nil
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9@%+=:,./_-]+$`)

// Quote returns s as one shell word, for display only: unchanged when it
// has no special characters, otherwise in single quotes.
func Quote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// escapeDouble escapes s for display inside double quotes.
func escapeDouble(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	return r.Replace(s)
}

// IsUsage reports whether err is a problem with the user's input.
func IsUsage(err error) bool {
	var ue *UsageError
	var me *MissingError
	return errors.As(err, &ue) || errors.As(err, &me)
}

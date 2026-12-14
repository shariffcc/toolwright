package history

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ts(sec int64) time.Time { return time.Unix(sec, 0).UTC() }

func commands(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Command
	}
	return out
}

func TestParseBash(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []Entry
	}{
		{"plain lines", "ls\ncd /tmp\n\ngit status\n", []Entry{
			{Shell: Bash, Command: "ls"}, {Shell: Bash, Command: "cd /tmp"}, {Shell: Bash, Command: "git status"},
		}},
		{"timestamps", "#1700000000\nls -la\n#1700000100\ngit log\n", []Entry{
			{Shell: Bash, Command: "ls -la", Time: ts(1700000000)},
			{Shell: Bash, Command: "git log", Time: ts(1700000100)},
		}},
		{"multi-line with timestamps", "#1700000000\nfor f in *; do\n  echo $f\ndone\n#1700000005\npwd\n", []Entry{
			{Shell: Bash, Command: "for f in *; do\n  echo $f\ndone", Time: ts(1700000000)},
			{Shell: Bash, Command: "pwd", Time: ts(1700000005)},
		}},
		{"lines before the first timestamp", "old1\nold2\n#1700000000\nnew\n", []Entry{
			{Shell: Bash, Command: "old1"}, {Shell: Bash, Command: "old2"},
			{Shell: Bash, Command: "new", Time: ts(1700000000)},
		}},
		{"a comment is a command, not a timestamp", "# just a note\n#12ab\nls\n", []Entry{
			{Shell: Bash, Command: "# just a note"}, {Shell: Bash, Command: "#12ab"}, {Shell: Bash, Command: "ls"},
		}},
		{"crlf", "ls\r\npwd\r\n", []Entry{{Shell: Bash, Command: "ls"}, {Shell: Bash, Command: "pwd"}}},
		{"empty", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, parseBash([]byte(tc.in)))
		})
	}
}

func TestParseZsh(t *testing.T) {
	// "é" is 0xc3 0xa9 in UTF-8; zsh stores 0xa9 metafied as 0x83 0x89.
	metafied := ": 1700000300:0;echo caf\xc3\x83\x89\n"
	cases := []struct {
		name string
		in   string
		want []Entry
	}{
		{"extended", ": 1700000000:0;ls -la\n: 1700000100:12;make build\n", []Entry{
			{Shell: Zsh, Command: "ls -la", Time: ts(1700000000)},
			{Shell: Zsh, Command: "make build", Time: ts(1700000100)},
		}},
		{"multi-line", ": 1700000000:0;for f in a b; do\\\n  echo $f\\\ndone\n: 1700000001:0;pwd\n", []Entry{
			{Shell: Zsh, Command: "for f in a b; do\n  echo $f\ndone", Time: ts(1700000000)},
			{Shell: Zsh, Command: "pwd", Time: ts(1700000001)},
		}},
		{"plain format", "ls\ngit status\n", []Entry{
			{Shell: Zsh, Command: "ls"}, {Shell: Zsh, Command: "git status"},
		}},
		{"semicolon in command", ": 1700000000:0;a; b\n", []Entry{
			{Shell: Zsh, Command: "a; b", Time: ts(1700000000)},
		}},
		{"metafied utf-8", metafied, []Entry{
			{Shell: Zsh, Command: "echo café", Time: ts(1700000300)},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, parseZsh([]byte(tc.in)))
		})
	}
}

func TestParseFish(t *testing.T) {
	in := "- cmd: git status\n  when: 1700000000\n" +
		"- cmd: echo a\\nb\n  when: 1700000100\n  paths:\n    - a\n" +
		"- cmd: printf '\\\\n'\n  when: 1700000200\n" +
		"- cmd: echo \\t stays\n"
	want := []Entry{
		{Shell: Fish, Command: "git status", Time: ts(1700000000)},
		{Shell: Fish, Command: "echo a\nb", Time: ts(1700000100)},
		{Shell: Fish, Command: `printf '\n'`, Time: ts(1700000200)},
		{Shell: Fish, Command: `echo \t stays`},
	}
	assert.Equal(t, want, parseFish([]byte(in)))
}

func TestSniff(t *testing.T) {
	assert.Equal(t, Fish, sniff([]byte("- cmd: ls\n  when: 1\n"), "/x/hist"))
	assert.Equal(t, Zsh, sniff([]byte(": 1700000000:0;ls\n"), "/x/hist"))
	assert.Equal(t, Zsh, sniff([]byte("ls\n"), "/x/.zsh_history"))
	assert.Equal(t, Bash, sniff([]byte("ls\n"), "/x/.myhist"))
}

func TestDefaultSources(t *testing.T) {
	env := map[string]string{"HISTFILE": "/h/custom", "ZDOTDIR": "/z", "XDG_DATA_HOME": "/d"}
	got := DefaultSources("/h", func(k string) string { return env[k] })
	assert.Equal(t, []Source{
		{Shell: "", Path: "/h/custom"},
		{Shell: Bash, Path: "/h/.bash_history"},
		{Shell: Zsh, Path: "/z/.zsh_history"},
		{Shell: Zsh, Path: "/h/.histfile"},
		{Shell: Fish, Path: "/d/fish/fish_history"},
	}, got)

	got = DefaultSources("/h", func(k string) string {
		if k == "HISTFILE" {
			return "/h/.bash_history"
		}
		return ""
	})
	assert.Equal(t, []Source{
		{Shell: "", Path: "/h/.bash_history"},
		{Shell: Zsh, Path: "/h/.zsh_history"},
		{Shell: Zsh, Path: "/h/.histfile"},
		{Shell: Fish, Path: "/h/.local/share/fish/fish_history"},
	}, got, "a path is read once")
}

// writeHome writes history files into a temp home and returns its sources.
func writeHome(t *testing.T, files map[string]string) []Source {
	t.Helper()
	home := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(home, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return DefaultSources(home, func(string) string { return "" })
}

func TestReadMergesDedupesNewestFirst(t *testing.T) {
	sources := writeHome(t, map[string]string{
		".bash_history":                  "#1700000000\ngit status\n#1700000300\nls\n",
		".zsh_history":                   ": 1700000100:0;make\n: 1700000400:0;git status\n",
		".local/share/fish/fish_history": "- cmd: cargo build\n  when: 1700000200\n",
	})
	rep, warnings := Read(Deps{ReadFile: os.ReadFile}, sources, Options{})
	assert.Empty(t, warnings)
	assert.Equal(t, []string{"git status", "ls", "cargo build", "make"}, commands(rep.Entries))
	assert.Equal(t, Zsh, rep.Entries[0].Shell, "the latest git status is kept (zsh's)")
	assert.Equal(t, ts(1700000400), rep.Entries[0].Time)
	assert.Equal(t, 4, rep.Matched)
	require.Len(t, rep.Sources, 3)
	assert.Equal(t, 2, rep.Sources[0].Entries)
}

func TestReadUntimedOrder(t *testing.T) {
	sources := writeHome(t, map[string]string{
		".bash_history": "first\nsecond\nfirst\nthird\n",
		".zsh_history":  ": 1700000000:0;timed\n",
	})
	rep, _ := Read(Deps{ReadFile: os.ReadFile}, sources, Options{})
	assert.Equal(t, []string{"timed", "third", "first", "second"}, commands(rep.Entries),
		"timed entries first; untimed by position, later is newer")
}

func TestReadRedactsSecrets(t *testing.T) {
	// Built at run time so this file never holds a real-looking secret
	// that scanners (tw env included) would flag.
	token := "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	awsKey := "AKIA" + "ABCDEFGHIJKLMNOP"
	keyHeader := "-----BEGIN " + "OPENSSH PRIVATE KEY-----"
	sources := writeHome(t, map[string]string{
		".bash_history": "export GITHUB_TOKEN=" + token + "\n" +
			"aws configure set aws_access_key_id " + awsKey + "\n" +
			"echo '" + keyHeader + "' > k\n" +
			"curl 'https://api.example.com/v1?page=2' -H 'Authorization: Bearer abc'\n",
	})
	rep, _ := Read(Deps{ReadFile: os.ReadFile}, sources, Options{})
	require.Len(t, rep.Entries, 4)
	assert.Equal(t, Entry{Shell: Bash, Command: "curl 'https://api.example.com/v1?page=2' -H 'Authorization: Bearer abc'"},
		rep.Entries[0], "only the tw env patterns: URLs and headers stay as typed")
	assert.Equal(t, "echo '[redacted]' > k", rep.Entries[1].Command)
	assert.Equal(t, "aws configure set aws_access_key_id [redacted]", rep.Entries[2].Command)
	assert.Equal(t, "export GITHUB_TOKEN=[redacted]", rep.Entries[3].Command)
	for _, e := range rep.Entries[1:] {
		assert.True(t, e.Redacted, e.Command)
	}

	// The filter sees only redacted text, so a query cannot find a secret.
	rep, _ = Read(Deps{ReadFile: os.ReadFile}, sources, Options{Query: "ghp_abc"})
	assert.Empty(t, rep.Entries)
}

func TestRedactSecretsMasksEveryMatch(t *testing.T) {
	a, b := "AKIA"+"ABCDEFGHIJKLMNOP", "AKIA"+"QRSTUVWXYZ234567"
	got, changed := redactSecrets(a + " " + b + " " + a)
	assert.True(t, changed)
	assert.Equal(t, "[redacted] [redacted] [redacted]", got)
	got, changed = redactSecrets("nothing here")
	assert.False(t, changed)
	assert.Equal(t, "nothing here", got)
}

func TestReadFilterAndLimit(t *testing.T) {
	sources := writeHome(t, map[string]string{
		".bash_history": "docker compose ps\ngit status\ndocker ps -a\nmake\nDocker logs web\n",
	})
	read := func(o Options) []string {
		rep, _ := Read(Deps{ReadFile: os.ReadFile}, sources, o)
		return commands(rep.Entries)
	}
	assert.Equal(t, []string{"Docker logs web", "docker ps -a", "docker compose ps"}, read(Options{Query: "docker"}), "case-insensitive")
	assert.Equal(t, []string{"docker ps -a", "docker compose ps"}, read(Options{Query: "docker ps"}), "every word must match")
	assert.Equal(t, []string{"docker ps -a", "docker compose ps"}, read(Options{Query: "dcp"}), "letters in order")
	assert.Equal(t, []string{"Docker logs web", "docker ps -a"}, read(Options{Query: "docker", Limit: 2}))
	assert.Empty(t, read(Options{Query: "zzz"}))

	rep, _ := Read(Deps{ReadFile: os.ReadFile}, sources, Options{Query: "docker", Limit: 1})
	assert.Equal(t, 3, rep.Matched, "matched counts before the limit")
}

func TestReadExactMatchesBeforeFuzzy(t *testing.T) {
	sources := writeHome(t, map[string]string{
		".bash_history": "git stash\ngst\ndocker\n",
	})
	rep, _ := Read(Deps{ReadFile: os.ReadFile}, sources, Options{Query: "gst"})
	assert.Equal(t, []string{"gst", "git stash"}, commands(rep.Entries))
}

func TestReadShellFilter(t *testing.T) {
	sources := writeHome(t, map[string]string{
		".bash_history": "from-bash\n",
		".zsh_history":  "from-zsh\n",
	})
	rep, _ := Read(Deps{ReadFile: os.ReadFile}, sources, Options{Shells: []string{Zsh}})
	assert.Equal(t, []string{"from-zsh"}, commands(rep.Entries))
}

func TestReadWarnings(t *testing.T) {
	sources := writeHome(t, nil)
	rep, warnings := Read(Deps{ReadFile: os.ReadFile}, sources, Options{})
	assert.Empty(t, rep.Entries)
	assert.NotNil(t, rep.Entries, "encodes as [] in JSON")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "no shell history found")

	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	sources = writeHome(t, map[string]string{".bash_history": "ls\n"})
	require.NoError(t, os.Chmod(sources[0].Path, 0o000))
	_, warnings = Read(Deps{ReadFile: os.ReadFile}, sources, Options{})
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "cannot read")
}

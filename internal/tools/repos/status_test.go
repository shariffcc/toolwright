package repos

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseStatus(t *testing.T) {
	const oid = "# branch.oid 1234567890abcdef1234567890abcdef12345678\n"
	tests := []struct {
		name string
		in   string
		want status
	}{
		{
			name: "clean, up to date",
			in:   oid + "# branch.head main\n# branch.upstream origin/main\n# branch.ab +0 -0\n",
			want: status{OID: "1234567890abcdef1234567890abcdef12345678", HasCommits: true,
				Branch: "main", Upstream: "origin/main", HasAB: true},
		},
		{
			name: "ahead and behind",
			in:   oid + "# branch.head dev\n# branch.upstream origin/dev\n# branch.ab +3 -1\n",
			want: status{OID: "1234567890abcdef1234567890abcdef12345678", HasCommits: true,
				Branch: "dev", Upstream: "origin/dev", HasAB: true, Ahead: 3, Behind: 1},
		},
		{
			name: "detached",
			in:   oid + "# branch.head (detached)\n",
			want: status{OID: "1234567890abcdef1234567890abcdef12345678", HasCommits: true, Detached: true},
		},
		{
			name: "no upstream",
			in:   oid + "# branch.head main\n",
			want: status{OID: "1234567890abcdef1234567890abcdef12345678", HasCommits: true, Branch: "main"},
		},
		{
			name: "upstream gone",
			in:   oid + "# branch.head feat\n# branch.upstream origin/feat\n",
			want: status{OID: "1234567890abcdef1234567890abcdef12345678", HasCommits: true,
				Branch: "feat", Upstream: "origin/feat", UpstreamGone: true},
		},
		{
			name: "empty repo",
			in:   "# branch.oid (initial)\n# branch.head main\n? notes.txt\n",
			want: status{Branch: "main", Untracked: 1},
		},
		{
			name: "changed, renamed, unmerged and untracked entries",
			in: oid + "# branch.head main\n" +
				"1 .M N... 100644 100644 100644 aaa bbb file.go\n" +
				"1 A. N... 000000 100644 100644 000 bbb new.go\n" +
				"2 R. N... 100644 100644 100644 aaa bbb R100 new name.go\told.go\n" +
				"u UU N... 100644 100644 100644 100644 a b c conflict.go\n" +
				"? scratch.txt\n? tmp/\n",
			want: status{OID: "1234567890abcdef1234567890abcdef12345678", HasCommits: true,
				Branch: "main", Changed: 4, Untracked: 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseStatus([]byte(tt.in))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseStatusBadAB(t *testing.T) {
	_, err := parseStatus([]byte("# branch.ab three -1\n"))
	require.Error(t, err)
}

func TestCountLines(t *testing.T) {
	assert.Equal(t, 0, countLines(nil))
	assert.Equal(t, 2, countLines([]byte("stash@{0}: WIP\nstash@{1}: WIP\n")))
}

func TestGitMessage(t *testing.T) {
	stderr := "hint: Diverging branches can't be fast-forwarded.\nhint: use --rebase\nfatal: Not possible to fast-forward, aborting.\n"
	assert.Equal(t, "fatal: Not possible to fast-forward, aborting.", gitMessage(stderr))
	assert.Equal(t, "something odd", gitMessage("\nsomething odd\nmore\n"))
	assert.Empty(t, gitMessage("hint: only hints\n"))
}

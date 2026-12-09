package output

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/testutil"
)

func TestDetectMode(t *testing.T) {
	tests := []struct {
		name string
		opts DetectOptions
		want Mode
	}{
		{"tty defaults to styled", DetectOptions{StdoutTTY: true}, ModeStyled},
		{"pipe defaults to plain", DetectOptions{}, ModePlain},
		{"json wins over everything", DetectOptions{JSON: true, Plain: true, StdoutTTY: true}, ModeJSON},
		{"plain flag", DetectOptions{Plain: true, StdoutTTY: true}, ModePlain},
		{"NO_COLOR beats config always", DetectOptions{NoColor: true, Color: "always", StdoutTTY: true}, ModePlain},
		{"config always on a pipe", DetectOptions{Color: "always"}, ModeStyled},
		{"config never on a tty", DetectOptions{Color: "never", StdoutTTY: true}, ModePlain},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DetectMode(tt.opts))
		})
	}
}

type sample struct {
	Port int    `json:"port"`
	Name string `json:"name"`
}

func TestEnvelopeJSON(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var buf bytes.Buffer
		env := NewEnvelope("ports", "0.1.0", []sample{{3000, "node"}}, nil, nil)
		require.NoError(t, WriteJSON(&buf, env))
		testutil.Golden(t, "envelope_ok", buf.Bytes())
	})
	t.Run("error with data", func(t *testing.T) {
		var buf bytes.Buffer
		err := apperr.New(apperr.CodeCheckFailed, "1 certificate expires within 14 days")
		env := NewEnvelope("ssl", "0.1.0", map[string]int{"days_left": 3}, []string{"chain incomplete"}, err)
		require.NoError(t, WriteJSON(&buf, env))
		testutil.Golden(t, "envelope_error", buf.Bytes())
	})
}

func sampleTable() Table {
	return Table{
		Headers: []string{"Proto", "Port", "Process"},
		Rows: [][]string{
			{"tcp", "22", "sshd"},
			{"tcp", "3000", "node"},
			{"udp", "5353", "avahi-daemon"},
		},
	}
}

func TestTablePlain(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModePlain, Stdout: &out, Stderr: &bytes.Buffer{}})
	r.Table(sampleTable())
	testutil.Golden(t, "table_plain", out.Bytes())
}

func TestTableStyled(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeStyled, Stdout: &out, Stderr: &bytes.Buffer{}})
	r.Table(sampleTable())
	testutil.Golden(t, "table_styled", out.Bytes())
}

func TestKVsPlain(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModePlain, Stdout: &out, Stderr: &bytes.Buffer{}})
	r.KVs([]KV{{"Hostname", "box"}, {"Kernel", "6.8.0"}})
	assert.Equal(t, "  Hostname: box\n  Kernel:   6.8.0\n", out.String())
}

func TestMessagesGoToStderr(t *testing.T) {
	var out, errOut bytes.Buffer
	r := New(Options{Mode: ModePlain, Stdout: &out, Stderr: &errOut})
	r.Warn("swap disabled")
	r.Note("scanned %d dirs", 3)
	r.Error("boom")

	assert.Empty(t, out.String(), "human messages must never pollute stdout")
	assert.Equal(t, "! swap disabled\n· scanned 3 dirs\ntw: boom\n", errOut.String())
}

func TestQuietSuppressesAllButErrors(t *testing.T) {
	var errOut bytes.Buffer
	r := New(Options{Mode: ModePlain, Stdout: &bytes.Buffer{}, Stderr: &errOut, Quiet: true})
	r.Warn("w")
	r.Note("n")
	r.Success("s")
	r.Error("e")
	assert.Equal(t, "tw: e\n", errOut.String())
}

func TestStatusPlainIsUnchanged(t *testing.T) {
	r := New(Options{Mode: ModePlain})
	assert.Equal(t, "92%", r.Status(LevelBad, "92%"))
}

func TestSpinnerIsNoopWithoutTTY(t *testing.T) {
	var errOut bytes.Buffer
	r := New(Options{Mode: ModeStyled, Stderr: &errOut, StderrTTY: false})
	stop := r.Spinner("working")
	stop()
	stop() // safe to call twice
	assert.Empty(t, errOut.String())
}

package cli

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/ports"
)

func TestRenderPortsGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderPorts(r, ports.Result{Sockets: []ports.Socket{
		{Proto: "udp", Address: "0.0.0.0", Port: 53, State: "UNCONN", User: "root", PID: 300, Process: "dnsmasq"},
		{Proto: "tcp", Address: "127.0.0.1", Port: 5432, State: "LISTEN", User: "postgres", PID: 200, Process: "postgres"},
		{Proto: "tcp", Address: "0.0.0.0", Port: 8080, State: "LISTEN", User: "root", Container: "web"},
	}}, ports.Options{})
	testutil.Golden(t, "ports_plain", buf.Bytes())
}

func TestPortsInvalidPortIsUsageError(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{{"ports", "0"}, {"ports", "http"}, {"ports", "kill", "70000"}, {"ports", "kill"}} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%v", args)
	}
}

// listen opens a TCP listener owned by the test process itself, so the
// sockets the tests look at are under our control.
func listen(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().(*net.TCPAddr).Port
}

func TestPortsShowsOwnListener(t *testing.T) {
	isolate(t)
	port := listen(t)

	code, out, _ := run(t, "ports", strconv.Itoa(port), "--json")
	require.Equal(t, apperr.ExitOK, code)
	var env struct {
		Data ports.Result `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Sockets, 1)
	assert.Equal(t, port, env.Data.Sockets[0].Port)
	assert.Equal(t, "LISTEN", env.Data.Sockets[0].State)
}

// The listener belongs to the test binary, which is "tw itself" here, so the
// plan must block it: this exercises the full kill path without any risk of
// signalling a real process.
func TestPortsKillRefusesToSignalItself(t *testing.T) {
	isolate(t)
	port := listen(t)

	code, out, _ := run(t, "ports", "kill", strconv.Itoa(port), "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Plan.Actions, 1)
	assert.Contains(t, env.Data.Plan.Actions[0].Blocked, "tw itself")
	assert.Empty(t, env.Data.Results)
}

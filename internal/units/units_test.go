package units

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSize(t *testing.T) {
	ok := map[string]int64{
		"0":      0,
		"512":    512,
		"1K":     1024,
		"100M":   100 * MiB,
		"100mb":  100 * MiB,
		"100MiB": 100 * MiB,
		"1.5G":   GiB + GiB/2,
		"2T":     2 * TiB,
		"10B":    10,
	}
	for in, want := range ok {
		got, err := ParseSize(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	got, err := ParseSize("  2T\t") // surrounding whitespace is ignored
	require.NoError(t, err)
	assert.Equal(t, 2*TiB, got)

	for _, bad := range []string{"", "M", "-1M", "abc", "1X", "NaN"} {
		_, err := ParseSize(bad)
		assert.Error(t, err, bad)
	}
}

func TestFormatSize(t *testing.T) {
	cases := map[int64]string{
		0:                 "0 B",
		1023:              "1023 B",
		1024:              "1.0 KiB",
		1536:              "1.5 KiB",
		3*GiB + GiB/5:     "3.2 GiB",
		5 * TiB:           "5.0 TiB",
		-2048:             "-2.0 KiB",
		2048 * TiB * 1024: "2048.0 PiB",
	}
	for in, want := range cases {
		assert.Equal(t, want, FormatSize(in), in)
	}
}

func TestParseDuration(t *testing.T) {
	ok := map[string]time.Duration{
		"30d":   30 * Day,
		"2w":    2 * Week,
		"1.5d":  36 * time.Hour,
		"12h":   12 * time.Hour,
		"1h30m": 90 * time.Minute,
		"0d":    0,
	}
	for in, want := range ok {
		got, err := ParseDuration(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"", "d", "-3d", "30x", "-1h"} {
		_, err := ParseDuration(bad)
		assert.Error(t, err, bad)
	}
}

func TestFormatAge(t *testing.T) {
	cases := map[time.Duration]string{
		-time.Second:     "0s",
		45 * time.Second: "45s",
		12 * time.Minute: "12m",
		5 * time.Hour:    "5h",
		3 * Day:          "3d",
		6 * Week:         "6w",
		120 * Day:        "4mo",
		800 * Day:        "2y",
	}
	for in, want := range cases {
		assert.Equal(t, want, FormatAge(in), in)
	}
}

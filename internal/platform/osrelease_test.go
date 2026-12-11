package platform

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseOSRelease(t *testing.T) {
	r := ParseOSRelease([]byte(`PRETTY_NAME="Ubuntu 24.04.1 LTS"
NAME="Ubuntu"
VERSION_ID="24.04"
ID=ubuntu
ID_LIKE=debian
VERSION_CODENAME=noble
# comment
`))
	assert.Equal(t, OSRelease{ID: "ubuntu", IDLike: "debian", VersionID: "24.04",
		PrettyName: "Ubuntu 24.04.1 LTS", Codename: "noble"}, r)
}

func TestSupported(t *testing.T) {
	cases := []struct {
		r    OSRelease
		want bool
	}{
		{OSRelease{ID: "debian", VersionID: "12"}, true},
		{OSRelease{ID: "debian", VersionID: "11"}, false},
		{OSRelease{ID: "debian"}, true}, // sid
		{OSRelease{ID: "ubuntu", VersionID: "22.04"}, true},
		{OSRelease{ID: "ubuntu", VersionID: "20.04"}, false},
		{OSRelease{ID: "linuxmint", IDLike: "ubuntu debian"}, true},
		{OSRelease{ID: "fedora"}, false},
	}
	for _, c := range cases {
		got, _ := c.r.Supported()
		assert.Equal(t, c.want, got, "%+v", c.r)
	}
}

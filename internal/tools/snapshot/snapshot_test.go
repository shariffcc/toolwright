package snapshot

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
)

func TestParseDpkg(t *testing.T) {
	out := "acl\t2.3.1-3\tinstalled\n" +
		"libc6:i386\t2.36-9\tinstalled\n" +
		"oldpkg\t1.0\tconfig-files\n" +
		"broken line\n" +
		"\t1\tinstalled\n"
	assert.Equal(t, []Package{{"acl", "2.3.1-3"}, {"libc6:i386", "2.36-9"}}, ParseDpkg([]byte(out)))
}

func TestParsePasswd(t *testing.T) {
	data := "root:x:0:0:root:/root:/bin/bash\n" +
		"daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\n" +
		"sync:x:4:65534:sync:/bin:/bin/sync\n" +
		"me:x:1000:1000:Me Myself,,,:/home/me:/usr/bin/zsh\n" +
		"svc:x:999:999::/var/lib/svc:/bin/false\n" +
		"# comment\n" +
		"bad:x:notanumber:1::/:/bin/sh\n" +
		"empty:x:1001:1001::/home/empty:\n"
	assert.Equal(t, []User{
		{Name: "root", UID: 0, Home: "/root", Shell: "/bin/bash"},
		{Name: "me", UID: 1000, Home: "/home/me", Shell: "/usr/bin/zsh"},
	}, ParsePasswd([]byte(data)))
}

func TestParseMounts(t *testing.T) {
	data := `sysfs /sys sysfs rw,nosuid 0 0
proc /proc proc rw 0 0
/dev/sda2 / ext4 rw,relatime 0 0
/dev/sda1 /boot/efi vfat rw 0 0
tmpfs /run tmpfs rw 0 0
tmpfs /run/user/1000 tmpfs rw 0 0
overlay /var/lib/docker/overlay2/abc/merged overlay rw 0 0
/dev/loop3 /snap/core/123 squashfs ro 0 0
/dev/sdb1 /mnt/My\040Disk ext4 rw 0 0
tmpfs /tmp tmpfs rw 0 0
cgroup2 /sys/fs/cgroup cgroup2 rw 0 0
`
	assert.Equal(t, []Mount{
		{Path: "/", Device: "/dev/sda2", FSType: "ext4"},
		{Path: "/boot/efi", Device: "/dev/sda1", FSType: "vfat"},
		{Path: "/run", Device: "tmpfs", FSType: "tmpfs"},
		{Path: "/mnt/My Disk", Device: "/dev/sdb1", FSType: "ext4"},
		{Path: "/tmp", Device: "tmpfs", FSType: "tmpfs"},
	}, ParseMounts([]byte(data)))
}

func TestUnescapeMount(t *testing.T) {
	tests := map[string]string{
		`/a\040b`:   "/a b",
		`/tail\040`: "/tail ",
		`/plain`:    "/plain",
		`/end\04`:   `/end\04`, // too short: kept as is
		`/x\134y`:   `/x\y`,
		`/bad\9zz`:  `/bad\9zz`,
	}
	for in, want := range tests {
		assert.Equal(t, want, unescapeMount(in), in)
	}
}

func TestMergeServices(t *testing.T) {
	files, err := ParseUnitFiles([]byte(`[{"unit_file":"ssh.service","state":"enabled","preset":"enabled"},
		{"unit_file":"getty@.service","state":"enabled","preset":null},
		{"unit_file":"apt-daily.service","state":"static","preset":null},
		{"unit_file":"bad.service","state":"enabled","preset":null}]`))
	require.NoError(t, err)
	units := []systemd.Unit{
		{Name: "ssh.service", Load: "loaded", Active: "active", Sub: "running"},
		{Name: "getty@tty1.service", Load: "loaded", Active: "active", Sub: "running"},
		{Name: "bad.service", Load: "loaded", Active: "failed", Sub: "failed"},
		{Name: "gone.service", Load: "not-found", Active: "inactive"},
		{Name: "run-r1.service", Load: "loaded", Active: "inactive", Sub: "dead"},
		{Name: "starting.service", Load: "loaded", Active: "activating", Sub: "start"},
	}
	assert.Equal(t, []Service{
		{Name: "ssh.service", Enabled: "enabled", State: "active"},
		{Name: "apt-daily.service", Enabled: "static", State: "inactive"},
		{Name: "bad.service", Enabled: "enabled", State: "failed"},
		{Name: "getty@tty1.service", State: "active"},
		{Name: "starting.service", State: "active"},
	}, MergeServices(files, units))

	_, err = ParseUnitFiles([]byte("not json"))
	assert.Error(t, err)
}

func TestEphemeralRange(t *testing.T) {
	lo, hi := EphemeralRange([]byte("40000\t50000\n"))
	assert.Equal(t, []int{40000, 50000}, []int{lo, hi})
	lo, hi = EphemeralRange([]byte("garbage"))
	assert.Equal(t, []int{32768, 60999}, []int{lo, hi})
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"before-upgrade", "v1.2", "a", "x_y", "2026"} {
		assert.NoError(t, ValidName(ok), ok)
	}
	for _, bad := range []string{"", "../x", "a/b", ".hidden", "-dash", "list", "rm", "diff", "help",
		"with space", "nul\x00", string(make([]byte, 65))} {
		assert.Error(t, ValidName(bad), "%q", bad)
	}
}

func TestFileNameRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 30, 5, 0, time.FixedZone("x", 3600))
	assert.Equal(t, "20261214T083005Z-before.json", FileName(at, "before"))
	assert.Equal(t, "20261214T083005Z.json", FileName(at, ""))

	tm, name, ok := ParseFileName("20261214T083005Z-before.json")
	require.True(t, ok)
	assert.Equal(t, "before", name)
	assert.True(t, tm.Equal(at))

	_, name, ok = ParseFileName("20261214T083005Z.json")
	assert.True(t, ok)
	assert.Empty(t, name)

	for _, bad := range []string{"notes.txt", "x.json", "20261214T083005Z-.json", "20261214T083005Z_x.json", "20261214T083005Z-a/b.json"} {
		_, _, ok := ParseFileName(bad)
		assert.False(t, ok, bad)
	}
}

func TestResolve(t *testing.T) {
	entries := []Entry{
		{File: "20261201T100000Z-before.json", Name: "before"},
		{File: "20261205T100000Z.json"},
		{File: "20261210T100000Z-before.json", Name: "before"},
		{File: "20261211T100000Z-after.json", Name: "after"},
	}
	tests := []struct {
		ref    string
		strict bool
		want   string
		err    string
	}{
		{ref: "20261205T100000Z.json", want: "20261205T100000Z.json"},
		{ref: "20261205T100000Z", want: "20261205T100000Z.json"},
		{ref: "before", want: "20261210T100000Z-before.json"}, // latest of that name
		{ref: "before", strict: true, err: "matches 2"},
		{ref: "after", strict: true, want: "20261211T100000Z-after.json"},
		{ref: "20261205T", want: "20261205T100000Z.json"},
		{ref: "202612", err: "matches 4"},
		{ref: "nothing", err: "no such snapshot"},
		{ref: "../../etc/passwd", err: "no such snapshot"},
		{ref: "", err: "no such snapshot"},
	}
	for _, tc := range tests {
		got, err := Resolve(entries, tc.ref, tc.strict)
		if tc.err != "" {
			require.Error(t, err, tc.ref)
			assert.Contains(t, err.Error(), tc.err, tc.ref)
			continue
		}
		require.NoError(t, err, tc.ref)
		assert.Equal(t, tc.want, got.File, tc.ref)
	}
	_, err := Resolve(entries, "nothing", false)
	assert.True(t, errors.Is(err, ErrNoMatch))
}

func sample() Snapshot {
	return Snapshot{
		TakenAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), Hostname: "box", Kernel: "6.1.0-18-amd64",
		Ports:      []Port{{"tcp", "0.0.0.0", 22, "sshd"}, {"udp", "0.0.0.0", 68, ""}},
		Packages:   []Package{{"curl", "7.88.1-10"}, {"git", "1:2.39.2-1"}},
		Services:   []Service{{Name: "ssh.service", Enabled: "enabled", State: "active"}},
		Jobs:       []Job{{Kind: "timer", Source: "apt-daily.timer", Schedule: "Every day at 06:00", Command: "apt-daily.service"}},
		Containers: []Container{{Name: "web", Image: "nginx:1.27", State: "running"}},
		Mounts:     []Mount{{Path: "/", Device: "/dev/sda2", FSType: "ext4"}},
		Users:      []User{{Name: "me", UID: 1000, Home: "/home/me", Shell: "/bin/bash"}},
	}
}

func TestCompareEqualAndChanged(t *testing.T) {
	a, b := sample(), sample()
	// Order and duplicates are not changes.
	b.Packages = []Package{{"git", "1:2.39.2-1"}, {"curl", "7.88.1-10"}, {"curl", "7.88.1-10"}}
	a.Normalize()
	b.Normalize()
	d, warnings := Compare(a, b, Ref{}, Ref{})
	assert.Zero(t, d.Changes)
	assert.Empty(t, warnings)
	assert.Len(t, d.Sections, len(Sections))

	b.Kernel = "6.1.0-21-amd64"
	b.Packages = []Package{{"curl", "7.88.1-10+deb12u5"}, {"jq", "1.6-2.1"}}
	b.Ports = append(b.Ports, Port{"tcp", "127.0.0.1", 5432, "postgres"})
	b.Ports[0].Process = "dropbear"
	b.Containers[0].State = "exited"
	b.Normalize()
	d, _ = Compare(a, b, Ref{}, Ref{})
	byName := map[string]SectionDiff{}
	for _, s := range d.Sections {
		byName[s.Section] = s
	}
	assert.Equal(t, []Change{{Key: "kernel", From: "6.1.0-18-amd64", To: "6.1.0-21-amd64"}}, byName["kernel"].Changed)
	assert.Equal(t, []Item{{Key: "jq", Value: "1.6-2.1"}}, byName["packages"].Added)
	assert.Equal(t, []Item{{Key: "git", Value: "1:2.39.2-1"}}, byName["packages"].Removed)
	assert.Equal(t, []Change{{Key: "curl", From: "7.88.1-10", To: "7.88.1-10+deb12u5"}}, byName["packages"].Changed)
	assert.Equal(t, []Item{{Key: "tcp 127.0.0.1:5432", Value: "postgres"}}, byName["ports"].Added)
	assert.Equal(t, []Change{{Key: "tcp 0.0.0.0:22", From: "sshd", To: "dropbear"}}, byName["ports"].Changed)
	assert.Equal(t, []Change{{Key: "web", From: "nginx:1.27, running", To: "nginx:1.27, exited"}}, byName["containers"].Changed)
	assert.Equal(t, 7, d.Changes)
}

func TestCompareSkippedAndRoot(t *testing.T) {
	a, b := sample(), sample()
	b.Containers = nil
	b.Skip(SectionContainers)
	b.AsRoot = true
	a.Normalize()
	b.Normalize()
	d, warnings := Compare(a, b, Ref{}, Ref{})
	assert.Zero(t, d.Changes, "a section missing on one side is not a change")
	assert.True(t, d.RootMismatch)
	assert.Len(t, warnings, 2)
	for _, s := range d.Sections {
		assert.Equal(t, s.Section == SectionContainers, s.Skipped, s.Section)
	}
}

func TestPortsSharingAKey(t *testing.T) {
	s := Snapshot{Ports: []Port{{"tcp", "::", 80, "nginx"}, {"tcp", "::", 80, "apache2"}, {"tcp", "::", 80, "nginx"}}}
	assert.Equal(t, map[string]string{"tcp [::]:80": "apache2, nginx"}, Items(s, SectionPorts))
}

func TestStoreListLoad(t *testing.T) {
	dir := t.TempDir()
	fsys := platform.OSFS{}
	entries, warnings, err := List(fsys, filepath.Join(dir, "missing"))
	require.NoError(t, err)
	assert.Empty(t, entries)
	assert.Empty(t, warnings)

	s := sample()
	s.Name, s.AsRoot = "before", true
	data, err := Encode(s)
	require.NoError(t, err)
	require.NoError(t, fsys.CreateExclusive(filepath.Join(dir, FileName(s.TakenAt, "before")), data, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "20261215T000000Z.json"), []byte("{broken"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(dir, "20261216T000000Z.json")))

	entries, warnings, err = List(fsys, dir)
	require.NoError(t, err)
	require.Len(t, entries, 2, "symlinks and foreign files are not snapshots")
	assert.Equal(t, "20261214T090000Z-before.json", entries[0].File)
	assert.True(t, entries[0].AsRoot)
	assert.Positive(t, entries[0].Size)
	assert.Equal(t, "20261215T000000Z.json", entries[1].File)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "damaged")

	got, err := Load(fsys, filepath.Join(dir, entries[0].File))
	require.NoError(t, err)
	assert.Equal(t, FormatVersion, got.Format)
	assert.Equal(t, s.Packages, got.Packages)
}

func TestLoadRefusesNewerFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "20261214T090000Z.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"format": 99}`), 0o600))
	_, err := Load(platform.OSFS{}, path)
	assert.ErrorContains(t, err, "newer tw")
}

func TestRedactCommand(t *testing.T) {
	const m = "[redacted]"
	tests := map[string]string{
		"/usr/local/bin/backup":                               "/usr/local/bin/backup",
		"PGPASSWORD=s3cret pg_dump db":                        "PGPASSWORD=" + m + " pg_dump db",
		"A=1 B='two words' cmd":                               "A=" + m + " B=" + m + " cmd",
		"cd /srv && TOKEN=abc ./sync":                         "cd /srv && TOKEN=" + m + " ./sync",
		"env AWS_SECRET=xyz aws s3 ls":                        "env AWS_SECRET=" + m + " aws s3 ls",
		"mysqldump -uroot -ps3cret db":                        "mysqldump -uroot -p" + m + " db",
		"ssh -p22 host":                                       "ssh -p22 host",
		"find /tmp -perm 600 -print -delete":                  "find /tmp -perm 600 -print -delete",
		"curl -u me:s3cret https://x":                         "curl -u me:" + m + " https://x",
		`curl -H "Authorization: Bearer abc.def" https://api`: `curl -H "Authorization: ` + m,
		"backup --token=abc --api-key xyz":                    "backup --token=" + m + " --api-key xyz",
		"curl https://user:pw@host/path?key=1":                "curl https://host/path",
		"run --password hunter2":                              "run --password " + m,
		"echo x > /dev/null 2>&1":                             "echo x > /dev/null 2>&1",
	}
	for in, want := range tests {
		got := RedactCommand(in)
		if strings.Contains(want, "Authorization") {
			assert.True(t, strings.HasPrefix(got, want), "%q -> %q", in, got)
			assert.NotContains(t, got, "abc.def")
			continue
		}
		assert.Equal(t, want, got, in)
	}
}

package dockerx

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/testutil"
)

const systemDF = `{
  "LayersSize": 123,
  "Images": [
    {"Id":"sha256:dangling","RepoTags":["<none>:<none>"],"Size":1000,"SharedSize":200,"Containers":0},
    {"Id":"sha256:untagged-nil","RepoTags":null,"Size":500,"SharedSize":-1,"Containers":0},
    {"Id":"sha256:used","RepoTags":["<none>:<none>"],"Size":9999,"SharedSize":0,"Containers":1},
    {"Id":"sha256:tagged","RepoTags":["nginx:latest"],"Size":7777,"SharedSize":0,"Containers":0}
  ],
  "Containers": [
    {"Id":"c1","Names":["/web"],"State":"running","SizeRw":50},
    {"Id":"c2","Names":["/old"],"State":"exited","SizeRw":300},
    {"Id":"c3","Names":["/new"],"State":"created","SizeRw":0}
  ],
  "Volumes": [
    {"Name":"pgdata","UsageData":{"Size":4000,"RefCount":1}},
    {"Name":"abc123","UsageData":{"Size":600,"RefCount":0}},
    {"Name":"unknown","UsageData":{"Size":-1,"RefCount":0}}
  ],
  "BuildCache": [
    {"ID":"b1","Size":2000,"InUse":false,"Shared":false},
    {"ID":"b2","Size":3000,"InUse":true,"Shared":false},
    {"ID":"b3","Size":4000,"InUse":false,"Shared":true}
  ]
}`

func TestDiskUsageAndReclaimable(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/system/df", r.URL.Path)
		_, _ = w.Write([]byte(systemDF))
	}))
	u, err := New(sock).DiskUsage(context.Background())
	require.NoError(t, err)
	assert.Len(t, u.Images, 4)
	assert.EqualValues(t, 123, u.LayersSize)

	assert.Equal(t, Reclaimable{
		DanglingImages: 2, DanglingImagesBytes: 800 + 500,
		StoppedContainers: 2, ContainersBytes: 300,
		BuildCacheRecords: 1, BuildCacheBytes: 2000,
		UnusedVolumes: 2, UnusedVolumesBytes: 600,
	}, u.Reclaimable())
}

// TestRemoveRequests checks the exact method, path and query each removal
// sends: no force, no volume removal, and noprune for images, so nothing
// beyond the previewed ID goes.
func TestRemoveRequests(t *testing.T) {
	const cid = "4f9a0c1b2d3e4f9a0c1b2d3e4f9a0c1b2d3e4f9a0c1b2d3e4f9a0c1b2d3e4f9a"
	const iid = "sha256:aa11bb22cc33dd44ee55ff66aa11bb22cc33dd44ee55ff66aa11bb22cc33dd44"
	var got []string
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusNoContent)
	}))
	c := New(sock)
	require.NoError(t, c.RemoveContainer(context.Background(), cid))
	require.NoError(t, c.RemoveImage(context.Background(), iid))
	assert.Equal(t, []string{
		"DELETE /containers/" + cid + "?",
		"DELETE /images/" + iid + "?noprune=1",
	}, got)
}

// IDs come from plans, which may be forged: anything that is not a docker
// ID never reaches the daemon.
func TestRemoveRefusesNonIDs(t *testing.T) {
	called := false
	sock := fakeDaemon(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	c := New(sock)
	for _, id := range []string{"", "prune", "../prune", "abc", "4f9a0c1b2d3e/../../build/prune", "NGINX:latest", "web"} {
		assert.Error(t, c.RemoveContainer(context.Background(), id), id)
		assert.Error(t, c.RemoveImage(context.Background(), id), id)
	}
	assert.False(t, called)
}

func TestRemoveError(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"container is running: stop the container before removing"}`))
	}))
	err := New(sock).RemoveContainer(context.Background(), "4f9a0c1b2d3e")
	assert.ErrorContains(t, err, "container is running")
}

func TestStoppedAndDangling(t *testing.T) {
	u := DiskUsage{
		Containers: []ContainerUsage{{ID: "r", State: "running"}, {ID: "p", State: "paused"},
			{ID: "x", State: "exited"}, {ID: "d", State: "dead"}, {ID: "c", State: "created"}},
		Images: []ImageUsage{{ID: "t", RepoTags: []string{"a:b"}}, {ID: "u", Containers: 2},
			{ID: "n", RepoTags: []string{"<none>:<none>"}}, {ID: "z", Containers: -1}},
	}
	var cs, is []string
	for _, c := range u.StoppedContainers() {
		cs = append(cs, c.ID)
	}
	for _, i := range u.DanglingImages() {
		is = append(is, i.ID)
	}
	assert.Equal(t, []string{"x", "d", "c"}, cs)
	assert.Equal(t, []string{"n", "z"}, is)
}

// A real response from a current daemon (dockerd 29.10, API 1.57, in a
// throwaway docker:dind). API 1.57 adds ImageUsage-style summaries next to
// the lists; the lists are what tw reads.
func TestDiskUsageRealCapture(t *testing.T) {
	body := testutil.Fixture(t, "docker/system-df.json")
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	u, err := New(sock).DiskUsage(context.Background())
	require.NoError(t, err)
	assert.EqualValues(t, 6811749, u.LayersSize)
	assert.Len(t, u.Images, 3)
	assert.Len(t, u.Containers, 3)
	assert.Len(t, u.Volumes, 2)
	assert.Len(t, u.BuildCache, 5)

	// By hand from the dump: one untagged unused image (RepoTags null,
	// 6776801 - 6757060 shared), "done" and "crashed" stopped (4096 each),
	// two unshared build cache records (8192 + 4096), "unused" (0 bytes).
	assert.Equal(t, Reclaimable{
		DanglingImages: 1, DanglingImagesBytes: 6776801 - 6757060,
		StoppedContainers: 2, ContainersBytes: 8192,
		BuildCacheRecords: 2, BuildCacheBytes: 12288,
		UnusedVolumes: 1, UnusedVolumesBytes: 0,
	}, u.Reclaimable())
}

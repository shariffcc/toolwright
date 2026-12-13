package dockerx

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	assert.Equal(t, Reclaimable{
		DanglingImages: 2, DanglingImagesBytes: 800 + 500,
		StoppedContainers: 2, ContainersBytes: 300,
		BuildCacheRecords: 1, BuildCacheBytes: 2000,
		UnusedVolumes: 2, UnusedVolumesBytes: 600,
	}, u.Reclaimable())
}

// TestPruneRequests checks the exact method, path and query each prune
// sends, since a wrong filter would delete far more than intended.
func TestPruneRequests(t *testing.T) {
	type req struct{ method, path, filters string }
	cases := []struct {
		name string
		call func(*Client) (int64, error)
		want req
	}{
		{"containers", func(c *Client) (int64, error) { return c.PruneContainers(context.Background()) },
			req{http.MethodPost, "/containers/prune", ""}},
		{"dangling images", func(c *Client) (int64, error) { return c.PruneImages(context.Background(), true) },
			req{http.MethodPost, "/images/prune", `{"dangling":["true"]}`}},
		{"all unused images", func(c *Client) (int64, error) { return c.PruneImages(context.Background(), false) },
			req{http.MethodPost, "/images/prune", `{"dangling":["false"]}`}},
		{"build cache", func(c *Client) (int64, error) { return c.PruneBuildCache(context.Background()) },
			req{http.MethodPost, "/build/prune", ""}},
		{"volumes", func(c *Client) (int64, error) { return c.PruneVolumes(context.Background()) },
			req{http.MethodPost, "/volumes/prune", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []req
			sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/version" { // PruneVolumes checks the API version first
					_, _ = w.Write([]byte(`{"Version":"27.0.0","ApiVersion":"1.47"}`))
					return
				}
				got = append(got, req{r.Method, r.URL.Path, r.URL.Query().Get("filters")})
				if len(r.URL.Query()) > 1 || (tc.want.filters == "" && len(r.URL.Query()) > 0) {
					t.Errorf("unexpected query %q", r.URL.RawQuery)
				}
				_, _ = w.Write([]byte(`{"SpaceReclaimed": 4242}`))
			}))
			n, err := tc.call(New(sock))
			require.NoError(t, err)
			assert.Equal(t, int64(4242), n)
			assert.Equal(t, []req{tc.want}, got)
		})
	}
}

func TestPruneError(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"a prune operation is already running"}`))
	}))
	_, err := New(sock).PruneBuildCache(context.Background())
	assert.ErrorContains(t, err, "already running")
}

// Before API 1.42, volume prune also deletes named volumes (databases), so
// PruneVolumes must refuse without sending the prune.
func TestPruneVolumesRefusesOldDaemon(t *testing.T) {
	for _, api := range []string{"1.41", "1.9", "garbage", ""} {
		pruned := false
		sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				_, _ = w.Write([]byte(`{"Version":"20.10.24","ApiVersion":"` + api + `"}`))
				return
			}
			pruned = true
		}))
		_, err := New(sock).PruneVolumes(context.Background())
		require.Error(t, err, api)
		assert.Contains(t, err.Error(), "named volumes")
		assert.False(t, pruned, "no prune request for API %q", api)
	}
}

func TestAPIAtLeast(t *testing.T) {
	assert.True(t, apiAtLeast("1.42", 1, 42))
	assert.True(t, apiAtLeast("1.47", 1, 42))
	assert.True(t, apiAtLeast("2.0", 1, 42))
	assert.False(t, apiAtLeast("1.41", 1, 42))
	assert.False(t, apiAtLeast("1.4", 1, 42))
}

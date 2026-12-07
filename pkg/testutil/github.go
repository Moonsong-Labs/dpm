package testutil

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

type GitHubReleaseAsset struct {
	Name string
	Body []byte
}

func GitHubReleaseServer(t *testing.T, listenerHost bool, assets ...GitHubReleaseAsset) string {
	t.Helper()

	listed := make([]map[string]string, 0, len(assets))
	bodies := make(map[string][]byte, len(assets))
	for _, asset := range assets {
		listed = append(listed, map[string]string{"name": asset.Name})
		if asset.Body != nil {
			bodies[asset.Name] = asset.Body
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/releases/tags/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"assets": listed})
		case strings.Contains(r.URL.Path, "/releases/download/"):
			name := path.Base(r.URL.Path)
			if unescaped, err := url.PathUnescape(name); err == nil {
				name = unescaped
			}
			body, ok := bodies[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	host := "github.com"
	if listenerHost {
		host = srv.Listener.Addr().String()
	}
	t.Setenv("DPM_TEST_GITHUB_API_BASE", srv.URL)
	t.Setenv("DPM_TEST_GITHUB_RELEASE_HOST", host)
	return host
}

// GitHubContentFile is one file of a commit served by GitHubContentServer.
type GitHubContentFile struct {
	Commit string
	Path   string
	Body   []byte

	// BlobID overrides the git blob id the API reports (default: that of Body).
	BlobID string
	// RawBody overrides the bytes the raw host serves (default: Body).
	RawBody []byte
	// RawStatus makes the raw host fail with this status.
	RawStatus int
}

// GitHubContent configures GitHubContentServer and counts the requests it gets.
type GitHubContent struct {
	Files []GitHubContentFile
	// APIStatus makes every API request fail with this status.
	APIStatus int

	APIRequests atomic.Int32
	RawRequests atomic.Int32
}

// GitHubContentServer fakes the GitHub contents API and raw file host, and makes
// dpm treat the repository at cloneURL as the GitHub repository they serve.
func GitHubContentServer(t *testing.T, cloneURL string, content *GitHubContent) *httptest.Server {
	t.Helper()

	const repoPath = "/org/repo/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dir, ok := strings.CutPrefix(r.URL.Path, "/repos"+repoPath+"contents/"); ok {
			content.APIRequests.Add(1)
			if content.APIStatus != 0 {
				http.Error(w, `{"message":"API rate limit exceeded"}`, content.APIStatus)
				return
			}
			if dir == "" {
				dir = "."
			}
			var listed []map[string]any
			for _, f := range content.Files {
				if f.Commit != r.URL.Query().Get("ref") || path.Dir(f.Path) != dir {
					continue
				}
				blobID := f.BlobID
				if blobID == "" {
					blobID = plumbing.ComputeHash(plumbing.BlobObject, f.Body).String()
				}
				listed = append(listed, map[string]any{
					"name": path.Base(f.Path), "path": f.Path, "type": "file", "size": len(f.Body), "sha": blobID,
				})
			}
			if listed == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(listed)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, repoPath); ok {
			content.RawRequests.Add(1)
			for _, f := range content.Files {
				if rest != f.Commit+"/"+f.Path {
					continue
				}
				if f.RawStatus != 0 {
					http.Error(w, "raw host failure", f.RawStatus)
					return
				}
				body := f.Body
				if f.RawBody != nil {
					body = f.RawBody
				}
				_, _ = w.Write(body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	t.Setenv("DPM_TEST_GITHUB_API_BASE", srv.URL)
	t.Setenv("DPM_TEST_GITHUB_RAW_BASE", srv.URL)
	t.Setenv("DPM_TEST_GITHUB_CONTENT_REPO", cloneURL)
	return srv
}

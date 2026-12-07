package githubrelease

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
)

const (
	defaultRawBase = "https://raw.githubusercontent.com"

	// lfsPointerPrefix starts every Git LFS pointer file, which GitHub serves
	// in place of the real file.
	lfsPointerPrefix = "version https://git-lfs.github.com/spec/"
	lfsPointerMax    = 1024
)

func rawBase() string {
	if base := os.Getenv("DPM_TEST_GITHUB_RAW_BASE"); base != "" {
		return strings.TrimSuffix(base, "/")
	}
	return defaultRawBase
}

// contentListings caches directory listings by request URL. A listing is for
// one commit, so it never changes, and dars of one repository usually share a directory.
var contentListings sync.Map // map[string][]contentEntry

type contentEntry struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	SHA  string `json:"sha"`
}

// ContentRepo reports whether single files of the repository at cloneURL can be
// downloaded from GitHub over HTTPS, and returns its owner and name.
func ContentRepo(cloneURL *url.URL) (owner, repo string, ok bool) {
	if cloneURL == nil {
		return "", "", false
	}
	if testRepo := os.Getenv("DPM_TEST_GITHUB_CONTENT_REPO"); testRepo != "" && cloneURL.String() == testRepo {
		return "org", "repo", true
	}
	if normaliseSchemelessGitHubURL(cloneURL).Host != "github.com" {
		return "", "", false
	}
	owner, repo, err := ParseGitHubRepo(cloneURL)
	return owner, repo, err == nil
}

// DownloadRepoFile downloads the file at filePath in commit of a GitHub repository,
// without cloning it. The contents are returned only when they hash to the git
// blob id GitHub reports for that path at that commit.
func DownloadRepoFile(ctx context.Context, owner, repo, commit, filePath string) ([]byte, error) {
	cleanPath := path.Clean(filePath)
	if cleanPath != filePath || cleanPath == "." || strings.HasPrefix(cleanPath, "../") || strings.HasPrefix(cleanPath, "/") {
		return nil, fmt.Errorf("unsupported file path %q", filePath)
	}

	entry, err := contentEntryFor(ctx, owner, repo, commit, cleanPath)
	if err != nil {
		return nil, err
	}
	if entry.Type != "file" || entry.Size <= 0 {
		return nil, fmt.Errorf("%q at commit %s in %s/%s is not a non-empty regular file", cleanPath, commit, owner, repo)
	}

	rawURL := fmt.Sprintf("%s/%s/%s/%s/%s", rawBase(), owner, repo, commit, escapePath(cleanPath))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download %q from %s/%s: %w", cleanPath, owner, repo, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download %q from %s/%s: HTTP %d", cleanPath, owner, repo, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, entry.Size+1))
	if err != nil {
		return nil, fmt.Errorf("failed to download %q from %s/%s: %w", cleanPath, owner, repo, err)
	}
	if len(body) <= lfsPointerMax && bytes.HasPrefix(body, []byte(lfsPointerPrefix)) {
		return nil, fmt.Errorf("%q in %s/%s is stored with Git LFS", cleanPath, owner, repo)
	}
	if got := gitBlobID(body); int64(len(body)) != entry.Size || got != entry.SHA {
		return nil, fmt.Errorf(
			"%q downloaded from %s/%s has git blob id %s, but commit %s has %s",
			cleanPath, owner, repo, got, commit, entry.SHA,
		)
	}
	return body, nil
}

// contentEntryFor returns what GitHub reports for filePath at commit, taken from
// the listing of its directory.
func contentEntryFor(ctx context.Context, owner, repo, commit, filePath string) (*contentEntry, error) {
	dir := path.Dir(filePath)
	if dir == "." {
		dir = ""
	}
	apiURL := fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s", apiBase(), owner, repo, escapePath(dir), url.QueryEscape(commit))
	name := path.Base(filePath)
	if cached, ok := contentListings.Load(apiURL); ok {
		return findContentEntry(cached.([]contentEntry), name, filePath, owner, repo, commit)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to list %q at commit %s in %s/%s: %w", dir, commit, owner, repo, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf(
			"failed to list %q at commit %s in %s/%s: HTTP %d: %s",
			dir, commit, owner, repo, resp.StatusCode, strings.TrimSpace(string(body)),
		)
	}

	var entries []contentEntry
	if err := json.NewDecoder(resp.Body).Decode(&entries); err != nil {
		return nil, fmt.Errorf("failed to decode the listing of %q in %s/%s: %w", dir, owner, repo, err)
	}
	contentListings.Store(apiURL, entries)
	return findContentEntry(entries, name, filePath, owner, repo, commit)
}

func findContentEntry(entries []contentEntry, name, filePath, owner, repo, commit string) (*contentEntry, error) {
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i], nil
		}
	}
	return nil, fmt.Errorf("%q not listed at commit %s in %s/%s", filePath, commit, owner, repo)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// gitBlobID returns the id git gives a file with these contents.
func gitBlobID(contents []byte) string {
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(contents))
	_, _ = h.Write(contents)
	return hex.EncodeToString(h.Sum(nil))
}

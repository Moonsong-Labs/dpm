package githubrelease

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitBlobID(t *testing.T) {
	// git hash-object of an empty file and of "hello\n"
	assert.Equal(t, "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391", gitBlobID(nil))
	assert.Equal(t, "ce013625030ba8dba906f756967f9e9ca394464a", gitBlobID([]byte("hello\n")))
}

func TestContentRepo(t *testing.T) {
	t.Setenv("DPM_TEST_GITHUB_RELEASE_HOST", "127.0.0.1:1234")

	for raw, want := range map[string]bool{
		"https://github.com/org/repo":       true,
		"https://github.com/org/repo.git":   true,
		"github.com/org/repo":               true,
		"https://gitlab.com/org/repo":       false,
		"https://github.com/org/group/repo": false,
		"ssh://git@github.com/org/repo":     false,
		"http://127.0.0.1:1234/org/repo":    false,
		"file:///tmp/repo":                  false,
	} {
		cloneURL, err := url.Parse(raw)
		require.NoError(t, err)
		owner, repo, ok := ContentRepo(cloneURL)
		assert.Equal(t, want, ok, raw)
		if ok {
			assert.Equal(t, "org", owner, raw)
			assert.Equal(t, "repo", repo, raw)
		}
	}

	_, _, ok := ContentRepo(nil)
	assert.False(t, ok)
}

func TestDownloadRepoFile_rejectsUnsupportedPaths(t *testing.T) {
	for _, p := range []string{"", ".", "../foo.dar", "/foo.dar", "a/../foo.dar", "./foo.dar"} {
		_, err := DownloadRepoFile(t.Context(), "org", "repo", "aaaa", p)
		require.Error(t, err, p)
		assert.Contains(t, err.Error(), "unsupported file path", p)
	}
}

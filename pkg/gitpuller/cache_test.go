package gitpuller

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pullPinnedFileRepoDar(t *testing.T, contents string) (*assistantconfig.Config, *damlpackage.ParsedDarDependency, *PulledGitDar) {
	t.Helper()
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	cloneURL := testutil.InitGitRepo(t, "loyalty.dar", []byte(contents))
	dep := mustGitDep(t, "git:"+cloneURL+"#main?path=loyalty.dar")

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	return config, dep.WithGitRef(pulled.ResolvedRef), pulled
}

func releaseDep(t *testing.T, contents string) (*assistantconfig.Config, *damlpackage.ParsedDarDependency) {
	t.Helper()
	const (
		tag   = "v1.0.0"
		asset = "pkg-1.0.0.dar"
	)
	host := testutil.GitHubReleaseServer(t, true,
		testutil.GitHubReleaseAsset{Name: asset, Body: []byte(contents)},
	)
	cloneURL, err := url.Parse("http://" + host + "/org/repo")
	require.NoError(t, err)

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())

	return config, &damlpackage.ParsedDarDependency{
		Git: gitparse.GitSource{CloneURL: cloneURL, Ref: tag, DarPath: asset, Release: true},
	}
}

func assertCachedDar(t *testing.T, pulled *PulledGitDar, contents string) {
	t.Helper()
	got, err := os.ReadFile(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, contents, string(got))

	recorded, err := os.ReadFile(pulled.DarFilePath + digestFileSuffix)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, strings.TrimSpace(string(recorded)))

	digest, err := FileDigest(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, digest)
}

func TestStoreDar_recordsDigestNextToDar(t *testing.T) {
	_, _, pulled := pullPinnedFileRepoDar(t, "fake dar contents")

	assert.True(t, strings.HasPrefix(pulled.Digest, "sha256:"))
	assertCachedDar(t, pulled, "fake dar contents")
}

func TestGitDarPuller_refetchesTamperedPinnedRepoCache(t *testing.T) {
	const darContents = "fake dar contents"
	config, pinned, pulled := pullPinnedFileRepoDar(t, darContents)
	require.True(t, DarIsCached(config, pinned))

	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))
	require.False(t, DarIsCached(config, pinned), "a DAR that differs from its recorded digest must not count as cached")
	require.ErrorIs(t, CheckCachedDar(config, pinned), ErrCachedDarUnverified)

	recovered, err := New(config).PullDar(t.Context(), pinned)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, recovered.Digest)
	assertCachedDar(t, recovered, darContents)
	assert.True(t, DarIsCached(config, pinned))
}

func TestGitDarPuller_refetchesPinnedRepoCacheWithoutDigest(t *testing.T) {
	const darContents = "fake dar contents"
	config, pinned, pulled := pullPinnedFileRepoDar(t, darContents)

	// a cache written before digests were recorded
	require.NoError(t, os.Remove(pulled.DarFilePath+digestFileSuffix))
	require.False(t, DarIsCached(config, pinned), "a DAR without a recorded digest must not count as cached")
	require.ErrorIs(t, CheckCachedDar(config, pinned), ErrCachedDarUnverified)

	recovered, err := New(config).PullDar(t.Context(), pinned)
	require.NoError(t, err)
	assertCachedDar(t, recovered, darContents)

	// the digest is recorded now, so the next pull reuses the cache without the repository
	workPath, err := config.GitWorkPathForRepo(pinned.Git.CloneURL)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(workPath))
	_, err = New(config).PullDar(t.Context(), pinned)
	require.NoError(t, err)
	assert.NoFileExists(t, workPath)
}

func TestGitDarPuller_refetchesTamperedReleaseCache(t *testing.T) {
	const darContents = "release dar contents"
	config, dep := releaseDep(t, darContents)

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	assertCachedDar(t, pulled, darContents)
	require.True(t, DarIsCached(config, dep))

	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))
	require.False(t, DarIsCached(config, dep))

	recovered, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, recovered.Digest)
	assertCachedDar(t, recovered, darContents)
}

func TestFetchMissingReleaseAssets_refetchesReleaseCacheWithoutDigest(t *testing.T) {
	const darContents = "release dar contents"
	config, dep := releaseDep(t, darContents)
	deps := []*damlpackage.ParsedDarDependency{dep}

	n, err := FetchMissingReleaseAssets(t.Context(), config, deps)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	cachedPath, err := config.CachePathForGitRelease(dep.Git.CloneURL, dep.Git.Ref, dep.Git.DarPath)
	require.NoError(t, err)
	require.NoError(t, os.Remove(cachedPath+digestFileSuffix))

	n, err = FetchMissingReleaseAssets(t.Context(), config, deps)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "a release asset without a recorded digest is downloaded again")

	n, err = FetchMissingReleaseAssets(t.Context(), config, deps)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "and only once")
}

func TestPullDarExpecting_acceptsMatchingDigest(t *testing.T) {
	config, pinned, pulled := pullPinnedFileRepoDar(t, "fake dar contents")

	again, err := New(config).PullDarExpecting(t.Context(), pinned, pulled.Digest)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, again.Digest)
}

func TestPullDarExpecting_refetchesCacheThatDiffersFromExpectedDigest(t *testing.T) {
	const darContents = "fake dar contents"
	config, pinned, pulled := pullPinnedFileRepoDar(t, darContents)

	// the DAR and its recorded digest were both replaced, so only the expected digest can tell
	_, err := StoreDar(pulled.DarFilePath, strings.NewReader("tampered"))
	require.NoError(t, err)
	require.True(t, DarIsCached(config, pinned))

	recovered, err := New(config).PullDarExpecting(t.Context(), pinned, pulled.Digest)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, recovered.Digest)
	assertCachedDar(t, recovered, darContents)
}

func TestPullDarExpecting_failsWhenRefetchedDarStillDiffers(t *testing.T) {
	config, pinned, pulled := pullPinnedFileRepoDar(t, "fake dar contents")
	expected := "sha256:" + strings.Repeat("0", 64)

	_, err := New(config).PullDarExpecting(t.Context(), pinned, expected)
	require.Error(t, err)
	assert.Contains(t, err.Error(), gitparse.FormatGitYamlLine(pinned.Git))
	assert.Contains(t, err.Error(), expected)
	assert.Contains(t, err.Error(), pulled.Digest)
	assert.Contains(t, err.Error(), assistantconfig.DpmLockFileName)
}

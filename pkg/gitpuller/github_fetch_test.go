package gitpuller

import (
	"net/http"
	"path/filepath"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	githubDarPath     = "packages/foo.dar"
	githubDarContents = "fake dar contents"
)

type githubFetchFixture struct {
	cloneURL string
	commit   string
	repo     *git.Repository
	content  *testutil.GitHubContent
}

// newGitHubFetchFixture creates a local repository holding the dar, and a fake
// GitHub serving that same file for the repository.
func newGitHubFetchFixture(t *testing.T) *githubFetchFixture {
	t.Helper()
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	cloneURL := testutil.InitGitRepo(t, githubDarPath, []byte(githubDarContents))
	repo, err := git.PlainOpen(testutil.DirFromFileCloneURL(cloneURL))
	require.NoError(t, err)
	mainRef, err := repo.Reference(plumbing.NewBranchReferenceName("main"), true)
	require.NoError(t, err)
	commit := mainRef.Hash().String()

	content := &testutil.GitHubContent{Files: []testutil.GitHubContentFile{
		{Commit: commit, Path: githubDarPath, Body: []byte(githubDarContents)},
	}}
	testutil.GitHubContentServer(t, mustGitDep(t, "git:"+cloneURL+"#main?path="+githubDarPath).Git.CloneURL.String(), content)

	return &githubFetchFixture{cloneURL: cloneURL, commit: commit, repo: repo, content: content}
}

func (f *githubFetchFixture) dep(t *testing.T, ref string) *damlpackage.ParsedDarDependency {
	t.Helper()
	return mustGitDep(t, "git:"+f.cloneURL+"#"+ref+"?path="+githubDarPath)
}

func newTestConfig(t *testing.T) *assistantconfig.Config {
	t.Helper()
	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())
	return config
}

func assertNotCloned(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) {
	t.Helper()
	workPath, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	assert.NoDirExists(t, workPath, "the repository must not be cloned")
}

func assertCloned(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) {
	t.Helper()
	workPath, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	assert.DirExists(t, filepath.Join(workPath, "repo", ".git"), "the repository must be cloned as a fallback")
}

func TestGitDarPuller_downloadsFromGitHubWithoutCloning(t *testing.T) {
	f := newGitHubFetchFixture(t)

	_, err := f.repo.CreateTag("v1-light", plumbing.NewHash(f.commit), nil)
	require.NoError(t, err)
	_, err = f.repo.CreateTag("v1-annotated", plumbing.NewHash(f.commit), &git.CreateTagOptions{
		Tagger:  &object.Signature{Name: "test", Email: "test@test"},
		Message: "v1",
	})
	require.NoError(t, err)

	for name, ref := range map[string]string{
		"pinned commit":   f.commit,
		"branch":          "main",
		"lightweight tag": "v1-light",
		"annotated tag":   "v1-annotated",
	} {
		t.Run(name, func(t *testing.T) {
			config := newTestConfig(t)
			dep := f.dep(t, ref)

			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)
			assert.Equal(t, f.commit, pulled.ResolvedRef)
			assertCachedDar(t, pulled, githubDarContents)
			expected, err := config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, f.commit)
			require.NoError(t, err)
			assert.Equal(t, expected, pulled.DarFilePath)
			assert.True(t, DarIsCached(config, dep.WithGitRef(f.commit)))
			assertNotCloned(t, config, dep)
		})
	}
}

func TestGitDarPuller_gitHubDownloadMatchesClone(t *testing.T) {
	f := newGitHubFetchFixture(t)
	dep := f.dep(t, "main")

	downloadConfig := newTestConfig(t)
	downloaded, err := PullGitDar(t.Context(), downloadConfig, dep)
	require.NoError(t, err)
	assertNotCloned(t, downloadConfig, dep)
	require.EqualValues(t, 1, f.content.RawRequests.Load())

	t.Setenv("DPM_TEST_GITHUB_CONTENT_REPO", "")
	cloneConfig := newTestConfig(t)
	cloned, err := PullGitDar(t.Context(), cloneConfig, dep)
	require.NoError(t, err)
	assertCloned(t, cloneConfig, dep)
	require.EqualValues(t, 1, f.content.RawRequests.Load(), "another host must not use the GitHub download")

	assert.Equal(t, cloned.Pulled.ResolvedRef, downloaded.Pulled.ResolvedRef)
	assert.Equal(t, cloned.Pulled.Digest, downloaded.Pulled.Digest)
	require.NotNil(t, cloned.Pinned)
	require.NotNil(t, downloaded.Pinned)
	assert.Equal(t, cloned.Pinned.Git.Ref, downloaded.Pinned.Git.Ref)

	clonedRel, err := filepath.Rel(cloneConfig.CachePath, cloned.Pulled.DarFilePath)
	require.NoError(t, err)
	downloadedRel, err := filepath.Rel(downloadConfig.CachePath, downloaded.Pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, clonedRel, downloadedRel)
}

func TestGitDarPuller_reusesVerifiedCacheForResolvedBranch(t *testing.T) {
	f := newGitHubFetchFixture(t)
	config := newTestConfig(t)

	_, err := New(config).PullDar(t.Context(), f.dep(t, "main"))
	require.NoError(t, err)
	_, err = New(config).PullDar(t.Context(), f.dep(t, "main"))
	require.NoError(t, err)

	assert.EqualValues(t, 1, f.content.RawRequests.Load(), "the branch still points at the cached commit")
}

func TestGitDarPuller_fallsBackToCloneWhenGitHubDownloadFails(t *testing.T) {
	lfsPointer := []byte("version https://git-lfs.github.com/spec/v1\noid sha256:" +
		"4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393\nsize 12345\n")

	for name, breakGitHub := range map[string]func(f *githubFetchFixture, srvClose func()){
		"API not found": func(f *githubFetchFixture, _ func()) {
			f.content.Files = nil
		},
		"API rate limit": func(f *githubFetchFixture, _ func()) {
			f.content.APIStatus = http.StatusForbidden
		},
		"API server error": func(f *githubFetchFixture, _ func()) {
			f.content.APIStatus = http.StatusInternalServerError
		},
		"network error": func(_ *githubFetchFixture, srvClose func()) {
			srvClose()
		},
		"raw file not found": func(f *githubFetchFixture, _ func()) {
			f.content.Files[0].RawStatus = http.StatusNotFound
		},
		"git LFS pointer": func(f *githubFetchFixture, _ func()) {
			f.content.Files[0].Body = lfsPointer
		},
		"blob id mismatch": func(f *githubFetchFixture, _ func()) {
			f.content.Files[0].RawBody = []byte("fake dar c0ntents")
		},
		"size mismatch": func(f *githubFetchFixture, _ func()) {
			f.content.Files[0].RawBody = []byte(githubDarContents + " and more")
		},
		"unreported blob id": func(f *githubFetchFixture, _ func()) {
			f.content.Files[0].BlobID = " "
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")
			cloneURL := testutil.InitGitRepo(t, githubDarPath, []byte(githubDarContents))
			repo, err := git.PlainOpen(testutil.DirFromFileCloneURL(cloneURL))
			require.NoError(t, err)
			mainRef, err := repo.Reference(plumbing.NewBranchReferenceName("main"), true)
			require.NoError(t, err)
			f := &githubFetchFixture{cloneURL: cloneURL, commit: mainRef.Hash().String(), repo: repo}
			f.content = &testutil.GitHubContent{Files: []testutil.GitHubContentFile{
				{Commit: f.commit, Path: githubDarPath, Body: []byte(githubDarContents)},
			}}
			dep := f.dep(t, f.commit)
			srv := testutil.GitHubContentServer(t, dep.Git.CloneURL.String(), f.content)
			breakGitHub(f, srv.Close)

			config := newTestConfig(t)
			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)
			assert.Equal(t, f.commit, pulled.ResolvedRef)
			assertCachedDar(t, pulled, githubDarContents)
			assertCloned(t, config, dep)
		})
	}
}

package gitpuller

import (
	"os"
	"path/filepath"
	"strings"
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

// partialFetchConfig makes git upload-pack serve what a hosting service serves:
// filtered fetches, and objects asked for by id.
const partialFetchConfig = "\n[uploadpack]\n\tallowFilter = true\n\tallowAnySHA1InWant = true\n"

type testRepo struct {
	t        *testing.T
	dir      string
	repo     *git.Repository
	cloneURL string
}

func newTestRepo(t *testing.T, partialFetch bool) *testRepo {
	t.Helper()
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	require.NoError(t, err)
	r := &testRepo{t: t, dir: dir, repo: repo, cloneURL: testutil.FileCloneURL(dir)}
	if partialFetch {
		r.allowPartialFetch()
	}
	return r
}

func (r *testRepo) allowPartialFetch() {
	r.t.Helper()
	f, err := os.OpenFile(filepath.Join(r.dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(r.t, err)
	_, err = f.WriteString(partialFetchConfig)
	require.NoError(r.t, err)
	require.NoError(r.t, f.Close())
}

func (r *testRepo) denyPartialFetch() {
	r.t.Helper()
	configPath := filepath.Join(r.dir, ".git", "config")
	contents, err := os.ReadFile(configPath)
	require.NoError(r.t, err)
	require.NoError(r.t, os.WriteFile(configPath, []byte(strings.ReplaceAll(string(contents), partialFetchConfig, "")), 0o644))
}

// commit writes files (repo-relative path to contents), commits them and moves main there.
func (r *testRepo) commit(files map[string]string) plumbing.Hash {
	r.t.Helper()
	w, err := r.repo.Worktree()
	require.NoError(r.t, err)
	for rel, contents := range files {
		abs := filepath.Join(r.dir, filepath.FromSlash(rel))
		require.NoError(r.t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(r.t, os.WriteFile(abs, []byte(contents), 0o644))
		_, err = w.Add(rel)
		require.NoError(r.t, err)
	}
	commit, err := w.Commit("commit", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@test"},
	})
	require.NoError(r.t, err)
	require.NoError(r.t, r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), commit)))
	return commit
}

func (r *testRepo) dep(ref, darPath string) *damlpackage.ParsedDarDependency {
	r.t.Helper()
	return mustGitDep(r.t, "git:"+r.cloneURL+"#"+ref+"?path="+darPath)
}

func newTestConfig(t *testing.T) *assistantconfig.Config {
	t.Helper()
	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())
	return config
}

func repoWasCloned(t *testing.T, config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) bool {
	t.Helper()
	workBase, err := config.GitWorkPathForRepo(dep.Git.CloneURL)
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(workBase, "repo"))
	return err == nil
}

func requireDar(t *testing.T, pulled *PulledGitDar, contents string) {
	t.Helper()
	got, err := os.ReadFile(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, contents, string(got))
	digest, err := verifyCachedDar(pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, pulled.Digest, digest)
}

func TestGitDarPuller_fetchesOnlyTheDar(t *testing.T) {
	repo := newTestRepo(t, true)
	first := repo.commit(map[string]string{
		"daml/dars/loyalty.dar": "first dar",
		"README.md":             "not needed",
	})
	second := repo.commit(map[string]string{"daml/dars/loyalty.dar": "second dar"})

	require.NoError(t, repo.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewTagReferenceName("v1"), first)))
	_, err := repo.repo.CreateTag("v1-annotated", first, &git.CreateTagOptions{
		Tagger:  &object.Signature{Name: "test", Email: "test@test"},
		Message: "v1",
	})
	require.NoError(t, err)

	cases := []struct {
		name, ref, contents string
		commit              plumbing.Hash
	}{
		{"branch", "main", "second dar", second},
		{"commit that is not a branch tip", first.String(), "first dar", first},
		{"lightweight tag", "v1", "first dar", first},
		{"annotated tag", "v1-annotated", "first dar", first},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := newTestConfig(t)
			dep := repo.dep(tc.ref, "daml/dars/loyalty.dar")

			pulled, err := New(config).PullDar(t.Context(), dep)
			require.NoError(t, err)

			assert.Equal(t, tc.commit.String(), pulled.ResolvedRef)
			requireDar(t, pulled, tc.contents)
			expected, err := config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, tc.commit.String())
			require.NoError(t, err)
			assert.Equal(t, expected, pulled.DarFilePath)
			assert.False(t, repoWasCloned(t, config, dep), "the repository must not be cloned")
		})
	}
}

func TestGitDarPuller_partialFetchMatchesClone(t *testing.T) {
	repo := newTestRepo(t, true)
	repo.commit(map[string]string{"daml/dars/loyalty.dar": "dar contents"})
	dep := repo.dep("main", "daml/dars/loyalty.dar")

	partialConfig := newTestConfig(t)
	partial, err := PullGitDar(t.Context(), partialConfig, dep)
	require.NoError(t, err)
	require.False(t, repoWasCloned(t, partialConfig, dep))

	repo.denyPartialFetch()
	cloneConfig := newTestConfig(t)
	cloned, err := PullGitDar(t.Context(), cloneConfig, dep)
	require.NoError(t, err)
	require.True(t, repoWasCloned(t, cloneConfig, dep))

	assert.Equal(t, cloned.Pulled.Digest, partial.Pulled.Digest)
	assert.Equal(t, cloned.Pulled.ResolvedRef, partial.Pulled.ResolvedRef)
	assert.Equal(t, cloned.Pinned.Git.Ref, partial.Pinned.Git.Ref)

	partialRel, err := filepath.Rel(partialConfig.CachePath, partial.Pulled.DarFilePath)
	require.NoError(t, err)
	cloneRel, err := filepath.Rel(cloneConfig.CachePath, cloned.Pulled.DarFilePath)
	require.NoError(t, err)
	assert.Equal(t, cloneRel, partialRel)
}

func TestGitDarPuller_clonesWhenServerHasNoPartialFetch(t *testing.T) {
	repo := newTestRepo(t, false)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep("main", "loyalty.dar")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)

	assert.Equal(t, commit.String(), pulled.ResolvedRef)
	requireDar(t, pulled, "dar contents")
	assert.True(t, repoWasCloned(t, config, dep))
}

func TestGitDarPuller_partialFetchRefetchesTamperedDar(t *testing.T) {
	repo := newTestRepo(t, true)
	commit := repo.commit(map[string]string{"loyalty.dar": "dar contents"})
	config := newTestConfig(t)
	dep := repo.dep(commit.String(), "loyalty.dar")

	pulled, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pulled.DarFilePath, []byte("tampered"), 0o644))

	pulledAgain, err := New(config).PullDar(t.Context(), dep)
	require.NoError(t, err)

	requireDar(t, pulledAgain, "dar contents")
	assert.False(t, repoWasCloned(t, config, dep))
}

// The clone decides what to say about a path that isn't a usable file, so its
// errors stay the same on a server that supports partial fetch.
func TestGitDarPuller_partialFetchLeavesBadPathsToClone(t *testing.T) {
	repo := newTestRepo(t, true)
	repo.commit(map[string]string{
		"dars.dar/loyalty.dar": "dar contents",
		"empty.dar":            "",
	})

	cases := []struct {
		name, darPath, expected string
	}{
		{"missing file", "dars.dar/missing.dar", "missing.dar"},
		{"directory", "dars.dar", "is a directory"},
		{"empty file", "empty.dar", "is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := newTestConfig(t)
			dep := repo.dep("main", tc.darPath)

			_, err := New(config).PullDar(t.Context(), dep)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.expected)
			assert.True(t, repoWasCloned(t, config, dep))
		})
	}
}

func TestGitDarPuller_partialFetchLeavesSymlinksToClone(t *testing.T) {
	repo := newTestRepo(t, true)
	outside := filepath.Join(t.TempDir(), "secret.dar")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(repo.dir, "loyalty.dar")))
	w, err := repo.repo.Worktree()
	require.NoError(t, err)
	_, err = w.Add("loyalty.dar")
	require.NoError(t, err)
	repo.commit(map[string]string{"README.md": "readme"})

	config := newTestConfig(t)
	_, err = New(config).PullDar(t.Context(), repo.dep("main", "loyalty.dar"))
	require.Error(t, err)
	assert.True(t,
		strings.Contains(err.Error(), "symlink points outside the repository") ||
			strings.Contains(err.Error(), "failed to resolve symlink"),
		"expected symlink rejection, got: %v", err,
	)
}

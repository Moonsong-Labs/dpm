package packagelock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/gitpuller"
	"daml.com/x/assistant/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	shaMain   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaStable = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fooLine   = "git:github.com/org/repo#main?path=packages/foo.dar"
	barLine   = "git:github.com/org/repo#main?path=packages/bar.dar"
)

func TestGitDependencyForUpdate_reusesSinglePin(t *testing.T) {
	main := gitDep(t, fooLine)
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), []*Dar{gitDar(main)})

	got, err := gitDependencyForUpdate(main, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaMain, got.Git.Ref)
	assert.Equal(t, "main", main.Git.Ref)
}

func TestGitDependencyForUpdate_reusesPinForDuplicateRef(t *testing.T) {
	main := gitDep(t, fooLine)
	withGitSuffix := gitDep(t, "git:github.com/org/repo.git#main?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(withGitSuffix)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), expected)

	for _, dep := range []*damlpackage.ParsedDarDependency{main, withGitSuffix} {
		got, err := gitDependencyForUpdate(dep, reuse)
		require.NoError(t, err)
		assert.Equal(t, shaMain, got.Git.Ref)
	}
}

func TestGitDependencyForUpdate_reusesPinsForDifferentPaths(t *testing.T) {
	foo := gitDep(t, fooLine)
	bar := gitDep(t, barLine)
	expected := []*Dar{gitDar(foo), gitDar(bar)}
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, barLine, shaStable),
	}}
	reuse := gitPinReuseFrom(lock, expected)

	gotFoo, err := gitDependencyForUpdate(foo, reuse)
	require.NoError(t, err)
	gotBar, err := gitDependencyForUpdate(bar, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaMain, gotFoo.Git.Ref)
	assert.Equal(t, shaStable, gotBar.Git.Ref)
}

func TestGitDependencyForUpdate_rejectsTwoLockedSHAs(t *testing.T) {
	main := gitDep(t, fooLine)
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, "git:github.com/org/repo#stable?path=packages/foo.dar", shaStable),
	}}
	reuse := gitPinReuseFrom(lock, []*Dar{gitDar(main)})

	_, err := gitDependencyForUpdate(main, reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "packages/foo.dar")
	assert.Contains(t, err.Error(), "github.com/org/repo")
	assert.Contains(t, err.Error(), "daml.yaml")
	assert.Equal(t, "main", main.Git.Ref)
}

func TestGitDependencyForUpdate_rejectsTwoRefsSharingOnePin(t *testing.T) {
	main := gitDep(t, fooLine)
	stable := gitDep(t, "git:github.com/org/repo#stable?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(stable)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), expected)

	_, err := gitDependencyForUpdate(main, reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fooLine)
	assert.Contains(t, err.Error(), "packages/foo.dar")
	assert.Contains(t, err.Error(), "github.com/org/repo")
}

func TestGitDependencyForUpdate_rejectsMutableRefBesidePinnedRef(t *testing.T) {
	main := gitDep(t, fooLine)
	pinned := main.WithGitRef(shaStable)
	expected := []*Dar{gitDar(main), gitDar(pinned)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaStable), expected)

	_, err := gitDependencyForUpdate(main, reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "packages/foo.dar")

	got, err := gitDependencyForUpdate(pinned, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaStable, got.Git.Ref)
}

func TestGitDependencyForUpdate_resolvesDistinctRefsWhenLockHasNoPin(t *testing.T) {
	main := gitDep(t, fooLine)
	stable := gitDep(t, "git:github.com/org/repo#stable?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(stable)}
	reuse := gitPinReuseFrom(nil, expected)

	gotMain, err := gitDependencyForUpdate(main, reuse)
	require.NoError(t, err)
	gotStable, err := gitDependencyForUpdate(stable, reuse)
	require.NoError(t, err)
	assert.Equal(t, "main", gotMain.Git.Ref)
	assert.Equal(t, "stable", gotStable.Git.Ref)
}

func TestGitDependencyForUpdate_leavesPinnedYAMLRef(t *testing.T) {
	pinned := gitDep(t, fooLine).WithGitRef(shaMain)
	other := gitDep(t, fooLine).WithGitRef(shaStable)
	expected := []*Dar{gitDar(pinned), gitDar(other)}
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, fooLine, shaStable),
	}}
	reuse := gitPinReuseFrom(lock, expected)

	got, err := gitDependencyForUpdate(pinned, reuse)
	require.NoError(t, err)
	assert.Same(t, pinned, got)
}

func TestGitDependencyForUpdate_keepsDuplicateLockedSHA(t *testing.T) {
	main := gitDep(t, fooLine)
	lock := &PackageLock{Dars: []*Dar{
		lockedDar(t, fooLine, shaMain),
		lockedDar(t, fooLine, shaMain),
	}}
	reuse := gitPinReuseFrom(lock, []*Dar{gitDar(main)})

	got, err := gitDependencyForUpdate(main, reuse)
	require.NoError(t, err)
	assert.Equal(t, shaMain, got.Git.Ref)
}

func TestGitDependencyForUpdate_nilDependency(t *testing.T) {
	got, err := gitDependencyForUpdate(nil, newGitPinReuse())
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestGitPinsFromExistingLock_missingFile(t *testing.T) {
	reuse := gitPinsFromExistingLock(filepath.Join(t.TempDir(), "missing.yaml"))
	assert.Empty(t, reuse.pins)
	assert.Empty(t, reuse.ambiguous)
}

func TestResolveGitDar_rejectsAmbiguousPinBeforeFetch(t *testing.T) {
	main := gitDep(t, fooLine)
	stable := gitDep(t, "git:github.com/org/repo#stable?path=packages/foo.dar")
	expected := []*Dar{gitDar(main), gitDar(stable)}
	reuse := gitPinReuseFrom(lockWith(t, fooLine, shaMain), expected)

	err := (&Locker{}).resolveGitDar(context.Background(), gitDar(main), reuse)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pin each ref to a commit SHA in daml.yaml")
	assert.Equal(t, "main", main.Git.Ref)
}

func TestVerifyGitDigests(t *testing.T) {
	darPath := filepath.Join(t.TempDir(), "foo.dar")
	require.NoError(t, os.WriteFile(darPath, []byte("dar contents"), 0o644))
	digest, err := gitpuller.FileDigest(darPath)
	require.NoError(t, err)

	locked := lockedDar(t, fooLine, shaMain)
	locked.Path = darPath
	locked.Digest = digest
	lock := &PackageLock{Dars: []*Dar{
		{URI: gitDep(t, fooLine).FullUrl, Path: "builtin-or-oci-are-not-checked"},
		lockedDar(t, barLine, shaMain), // no digest recorded
		locked,
	}}
	require.NoError(t, lock.VerifyGitDigests())

	require.NoError(t, os.WriteFile(darPath, []byte("tampered"), 0o644))
	tampered, err := gitpuller.FileDigest(darPath)
	require.NoError(t, err)

	err = lock.VerifyGitDigests()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "foo.dar")
	assert.Contains(t, err.Error(), digest)
	assert.Contains(t, err.Error(), tampered)
	assert.Contains(t, err.Error(), "dpm install package")

	require.NoError(t, os.Remove(darPath))
	err = lock.VerifyGitDigests()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dpm install package")
}

func TestResolveGitDar_checksLockedDigest(t *testing.T) {
	t.Setenv("DPM_TEST_ALLOW_FILE_GIT", "true")

	const darContents = "fake dar contents"
	cloneURL := testutil.InitGitRepo(t, "packages/foo.dar", []byte(darContents))
	main := gitDep(t, "git:"+cloneURL+"#main?path=packages/foo.dar")

	config, err := assistantconfig.GetWithCustomDamlHome(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, config.EnsureDirs())
	locker := New(config, Regular)

	first := gitDar(main)
	require.NoError(t, locker.resolveGitDar(t.Context(), first, newGitPinReuse()))
	require.True(t, strings.HasPrefix(first.Digest, "sha256:"))
	lock := &PackageLock{Dars: []*Dar{first}}

	t.Run("replaces a cached dar that differs from the lock", func(t *testing.T) {
		_, err := gitpuller.StoreDar(first.Path, strings.NewReader("tampered"))
		require.NoError(t, err)

		again := gitDar(main)
		require.NoError(t, locker.resolveGitDar(t.Context(), again, gitPinReuseFrom(lock, []*Dar{again})))
		assert.Equal(t, first.Digest, again.Digest)
		got, err := os.ReadFile(again.Path)
		require.NoError(t, err)
		assert.Equal(t, darContents, string(got))
	})

	t.Run("fails when the fetched dar differs from the lock", func(t *testing.T) {
		wrong := "sha256:" + strings.Repeat("0", 64)
		stale := &PackageLock{Dars: []*Dar{{URI: first.URI, Path: first.Path, Digest: wrong}}}

		again := gitDar(main)
		err := locker.resolveGitDar(t.Context(), again, gitPinReuseFrom(stale, []*Dar{again}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "packages/foo.dar")
		assert.Contains(t, err.Error(), wrong)
		assert.Contains(t, err.Error(), first.Digest)
	})
}

func gitPinReuseFrom(lock *PackageLock, expected []*Dar) gitPinReuse {
	reuse := gitPinsFromLock(lock)
	reuse.disallowSharedMutablePins(expected)
	return reuse
}

func gitDep(t *testing.T, raw string) *damlpackage.ParsedDarDependency {
	t.Helper()
	parsed, err := gitparse.ParseGitDependency(raw)
	require.NoError(t, err)
	return damlpackage.FromGit(parsed)
}

func gitDar(dep *damlpackage.ParsedDarDependency) *Dar {
	return &Dar{URI: dep.FullUrl, Dependency: dep}
}

func lockWith(t *testing.T, raw, sha string) *PackageLock {
	t.Helper()
	return &PackageLock{Dars: []*Dar{lockedDar(t, raw, sha)}}
}

func lockedDar(t *testing.T, raw, sha string) *Dar {
	t.Helper()
	return &Dar{URI: gitDep(t, raw).WithGitRef(sha).FullUrl}
}

package gitpuller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/utils"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/sideband"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/storage/memory"
)

// errPartialFetchUnsupported means the server can't serve a partial fetch, so
// cloning is the expected way to get the file rather than a failure worth reporting.
var errPartialFetchUnsupported = errors.New("server does not support partial fetch")

// conclusiveError is an answer that cloning the repository would not change: the
// ref doesn't exist, or the commit has no usable file at the dar path.
type conclusiveError struct {
	err error
}

func (e *conclusiveError) Error() string { return e.err.Error() }

func conclusivef(format string, args ...any) error {
	return &conclusiveError{err: fmt.Errorf(format, args...)}
}

// pullDarWithoutClone caches the .dar of a git dependency by fetching only the
// commit, its trees and that one file, instead of cloning the repository. done is
// false whenever the caller has to clone: a server without partial fetch support,
// a failed request, or a path the clone has to judge (a symlink, a submodule, or
// a name that only differs in case).
func (p *GitDarPuller) pullDarWithoutClone(ctx context.Context, dep *damlpackage.ParsedDarDependency) (pulled *PulledGitDar, done bool, err error) {
	pulled, err = p.fetchDarOnly(ctx, dep)
	if err == nil {
		return pulled, true, nil
	}

	var conclusive *conclusiveError
	if errors.As(err, &conclusive) {
		return nil, true, conclusive.err
	}
	if ctx.Err() != nil {
		return nil, true, fmt.Errorf("failed to fetch git repository %s (ref %q): %w", dep.Git.CloneURL, dep.Git.Ref, ctx.Err())
	}
	if !errors.Is(err, errPartialFetchUnsupported) {
		_, _ = fmt.Fprintf(os.Stderr, "Couldn't fetch only the dar file, cloning the repository instead: %v\n", err)
	}
	return nil, false, nil
}

func (p *GitDarPuller) fetchDarOnly(ctx context.Context, dep *damlpackage.ParsedDarDependency) (*PulledGitDar, error) {
	cloneURL := dep.Git.CloneURL.String()

	darPath := path.Clean(filepath.ToSlash(dep.Git.DarPath))
	if darPath == "." || path.IsAbs(darPath) || darPath == ".." || strings.HasPrefix(darPath, "../") {
		return nil, fmt.Errorf("invalid dar path %q", dep.Git.DarPath)
	}

	commitSHA := dep.Git.Ref
	if !plumbing.IsHash(commitSHA) {
		var err error
		commitSHA, err = resolveRemoteCommit(ctx, cloneURL, dep.Git.Ref)
		if errors.Is(err, errRemoteRefNotFound) {
			return nil, conclusivef("failed to fetch git repository %s (ref %q): %w", cloneURL, dep.Git.Ref, err)
		}
		if err != nil {
			return nil, err
		}
	}

	cachedDar, err := p.config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, commitSHA)
	if err != nil {
		return nil, err
	}
	if digest, ok := cachedDarDigest(cachedDar); ok {
		return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
	}

	commitHash := plumbing.NewHash(commitSHA)
	objects, err := fetchCommitTrees(ctx, cloneURL, commitHash)
	if err != nil {
		return nil, err
	}
	commit, err := object.GetCommit(objects, commitHash)
	if err != nil {
		return nil, fmt.Errorf("couldn't read commit %s: %w", commitSHA, err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("couldn't read the tree of commit %s: %w", commitSHA, err)
	}
	entry, err := findDarEntry(objects, tree, darPath)
	if errors.Is(err, errDarNotInTree) {
		return nil, conclusivef(
			"dar file %q not found at commit %s in %s; ensure the repository contains a pre-built .dar at that path",
			dep.Git.DarPath, commitSHA, cloneURL,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("%q at commit %s: %w", darPath, commitSHA, err)
	}
	if entry.Mode == filemode.Dir {
		return nil, conclusivef("dar path %q at commit %s in %s is a directory, expected a .dar file", dep.Git.DarPath, commitSHA, cloneURL)
	}

	// the file itself, asked for by the blob id recorded in the tree
	file := memory.NewStorage()
	if err := fetchObjects(ctx, cloneURL, file, []plumbing.Hash{entry.Hash}, false); err != nil {
		return nil, err
	}
	blob, err := object.GetBlob(file, entry.Hash)
	if err != nil {
		return nil, fmt.Errorf("couldn't read %q at commit %s: %w", darPath, commitSHA, err)
	}
	if blob.Size == 0 {
		return nil, conclusivef(
			"dar file %q at commit %s in %s is empty; ensure the repository contains a non-empty pre-built .dar at that path",
			dep.Git.DarPath, commitSHA, cloneURL,
		)
	}
	contents, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = contents.Close() }()

	if err := utils.AtomicWriteFile(cachedDar, contents); err != nil {
		return nil, fmt.Errorf("failed to cache dar from git: %w", err)
	}
	digest, err := fileDigest(cachedDar)
	if err != nil {
		return nil, err
	}
	return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
}

// cachedDarDigest returns the digest of a non-empty .dar that is already cached.
func cachedDarDigest(cachedDar string) (string, bool) {
	info, err := os.Stat(cachedDar)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", false
	}
	digest, err := fileDigest(cachedDar)
	return digest, err == nil
}

// commitTrees keeps the commit and trees fetched from a repository, by clone URL
// and commit, so that several dars at one commit fetch them once per run.
var commitTrees sync.Map // map[string]*memory.Storage

// fetchCommitTrees returns a commit and its trees, without any file contents. The
// result is shared and must not be written to.
func fetchCommitTrees(ctx context.Context, cloneURL string, commit plumbing.Hash) (*memory.Storage, error) {
	key := cloneURL + "\x00" + commit.String()
	if objects, ok := commitTrees.Load(key); ok {
		return objects.(*memory.Storage), nil
	}

	objects := memory.NewStorage()
	if err := fetchObjects(ctx, cloneURL, objects, []plumbing.Hash{commit}, true); err != nil {
		return nil, err
	}
	shared, _ := commitTrees.LoadOrStore(key, objects)
	return shared.(*memory.Storage), nil
}

// errDarNotInTree means the commit has nothing at the dar path.
var errDarNotInTree = errors.New("not found")

// findDarEntry walks tree down to darPath and returns its entry: a regular file
// or a directory. Anything else is an error other than errDarNotInTree, because a
// checkout may still resolve it: a symlink or a submodule on the way, or a name
// that only differs in case on a case-insensitive filesystem.
func findDarEntry(objects storer.EncodedObjectStorer, tree *object.Tree, darPath string) (*object.TreeEntry, error) {
	names := strings.Split(darPath, "/")
	for i, name := range names {
		var entry *object.TreeEntry
		differsInCase := false
		for j := range tree.Entries {
			if tree.Entries[j].Name == name {
				entry = &tree.Entries[j]
				break
			}
			if strings.EqualFold(tree.Entries[j].Name, name) {
				differsInCase = true
			}
		}
		if entry == nil {
			if differsInCase {
				return nil, fmt.Errorf("%q only matches a name that differs in case", name)
			}
			return nil, errDarNotInTree
		}

		last := i == len(names)-1
		switch entry.Mode {
		case filemode.Regular, filemode.Executable:
			if !last {
				return nil, errDarNotInTree
			}
			return entry, nil
		case filemode.Dir:
			if last {
				return entry, nil
			}
			tree, _ = object.GetTree(objects, entry.Hash)
			if tree == nil {
				return nil, fmt.Errorf("couldn't read directory %q", name)
			}
		default:
			return nil, fmt.Errorf("%q is not a regular file or directory", name)
		}
	}
	return nil, errDarNotInTree
}

// fetchObjects asks the remote for wants and stores what it sends. With
// withoutBlobs it asks for a single commit and its trees but none of the file
// contents (a shallow fetch filtered with blob:none). go-git names every object
// by hashing its contents, so an object read back by its id is the one git
// recorded.
func fetchObjects(ctx context.Context, cloneURL string, objects storer.Storer, wants []plumbing.Hash, withoutBlobs bool) (err error) {
	endpoint, err := transport.NewEndpoint(cloneURL)
	if err != nil {
		return err
	}
	gitClient, err := client.NewClient(endpoint)
	if err != nil {
		return err
	}
	session, err := gitClient.NewUploadPackSession(endpoint, nil)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()

	advertised, err := session.AdvertisedReferencesContext(ctx)
	if err != nil {
		return err
	}

	request := packp.NewUploadPackRequestFromCapabilities(advertised.Capabilities)
	request.Wants = wants
	if withoutBlobs {
		if !advertised.Capabilities.Supports(capability.Filter) || !advertised.Capabilities.Supports(capability.Shallow) {
			return errPartialFetchUnsupported
		}
		if err := request.Capabilities.Set(capability.Filter); err != nil {
			return err
		}
		if err := request.Capabilities.Set(capability.Shallow); err != nil {
			return err
		}
		request.Filter = packp.FilterBlobNone()
		request.Depth = packp.DepthCommits(1)
	}

	response, err := session.UploadPack(ctx, request)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := response.Close(); err == nil {
			err = closeErr
		}
	}()

	var pack io.Reader = response
	switch {
	case request.Capabilities.Supports(capability.Sideband64k):
		pack = sideband.NewDemuxer(sideband.Sideband64k, response)
	case request.Capabilities.Supports(capability.Sideband):
		pack = sideband.NewDemuxer(sideband.Sideband, response)
	}
	return packfile.UpdateObjectStorage(objects, pack)
}

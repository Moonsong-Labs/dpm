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

	"daml.com/x/assistant/pkg/damlpackage"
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

// pullDarWithoutClone caches the .dar of a git dependency by fetching only the
// commit, its trees and that one file, instead of cloning the repository. It
// reports false whenever the caller has to clone: a server without partial fetch
// support, a failed request, or a path the clone has to judge (missing, empty, a
// directory or a symlink).
func (p *GitDarPuller) pullDarWithoutClone(ctx context.Context, dep *damlpackage.ParsedDarDependency) (*PulledGitDar, bool) {
	pulled, err := p.fetchDarOnly(ctx, dep)
	if err != nil {
		if !errors.Is(err, errPartialFetchUnsupported) {
			_, _ = fmt.Fprintf(os.Stderr, "Couldn't fetch only the dar file, cloning the repository instead: %v\n", err)
		}
		return nil, false
	}
	return pulled, true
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
		if err != nil {
			return nil, err
		}
	}

	cachedDar, err := p.config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, commitSHA)
	if err != nil {
		return nil, err
	}
	if digest, ok := reuseCachedDar(cachedDar); ok {
		return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
	}

	// objects are only kept for the duration of the fetch: the commit, its trees and one file
	objects := memory.NewStorage()
	commitHash := plumbing.NewHash(commitSHA)

	// the commit and its trees, without any file contents
	if err := fetchObjects(ctx, cloneURL, objects, []plumbing.Hash{commitHash}, true); err != nil {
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
	entry, err := tree.FindEntry(darPath)
	if err != nil {
		return nil, fmt.Errorf("couldn't find %q at commit %s: %w", darPath, commitSHA, err)
	}
	if entry.Mode != filemode.Regular && entry.Mode != filemode.Executable {
		return nil, fmt.Errorf("%q at commit %s is not a regular file", darPath, commitSHA)
	}

	// the file itself, asked for by the blob id recorded in the tree
	if err := fetchObjects(ctx, cloneURL, objects, []plumbing.Hash{entry.Hash}, false); err != nil {
		return nil, err
	}
	blob, err := object.GetBlob(objects, entry.Hash)
	if err != nil {
		return nil, fmt.Errorf("couldn't read %q at commit %s: %w", darPath, commitSHA, err)
	}
	if blob.Size == 0 {
		return nil, fmt.Errorf("%q at commit %s is empty", darPath, commitSHA)
	}
	contents, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = contents.Close() }()

	digest, err := StoreDar(cachedDar, contents)
	if err != nil {
		return nil, fmt.Errorf("failed to cache dar from git: %w", err)
	}
	return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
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

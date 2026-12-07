package gitpuller

import (
	"bytes"
	"context"
	"fmt"
	"os"

	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/githubrelease"
	"daml.com/x/assistant/pkg/gitparse"
	"github.com/go-git/go-git/v5/plumbing"
)

// pullDarFromGitHub caches the .dar of a github.com dependency by downloading that
// one file over HTTPS instead of cloning the repository. It reports false, after
// saying why, whenever the caller has to clone: another host, a failed request, or
// a file that can't be checked against the git blob id of the commit.
func (p *GitDarPuller) pullDarFromGitHub(ctx context.Context, dep *damlpackage.ParsedDarDependency) (*PulledGitDar, bool) {
	owner, repo, ok := githubrelease.ContentRepo(dep.Git.CloneURL)
	if !ok {
		return nil, false
	}

	pulled, err := p.downloadDarFromGitHub(ctx, dep, owner, repo)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Couldn't download the file from GitHub, cloning the repository instead: %v\n", err)
		return nil, false
	}
	return pulled, true
}

func (p *GitDarPuller) downloadDarFromGitHub(ctx context.Context, dep *damlpackage.ParsedDarDependency, owner, repo string) (*PulledGitDar, error) {
	commitSHA := dep.Git.Ref
	if !plumbing.IsHash(commitSHA) {
		var err error
		commitSHA, err = resolveRemoteCommit(ctx, dep.Git.CloneURL.String(), dep.Git.Ref)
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

	_, _ = fmt.Fprintf(os.Stderr, "Resolving git dependency: downloading %s from GitHub\n", gitparse.DescribeGitFetch(dep.Git))

	contents, err := githubrelease.DownloadRepoFile(ctx, owner, repo, commitSHA, dep.Git.DarPath)
	if err != nil {
		return nil, err
	}
	digest, err := StoreDar(cachedDar, bytes.NewReader(contents))
	if err != nil {
		return nil, err
	}
	return &PulledGitDar{ResolvedRef: commitSHA, DarFilePath: cachedDar, Digest: digest}, nil
}

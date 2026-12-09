package gitpuller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"daml.com/x/assistant/pkg/assistantconfig"
	"daml.com/x/assistant/pkg/damlpackage"
	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/utils"
)

// digestFileSuffix names the file next to a cached .dar that records its digest.
const digestFileSuffix = ".digest"

var (
	// ErrDarNotCached reports that the cache has no .dar for a dependency.
	ErrDarNotCached = errors.New("dar is not cached")
	// ErrCachedDarUnverified reports a cached .dar with a missing or different recorded digest.
	ErrCachedDarUnverified = errors.New("cached dar failed verification")
)

// StoreDar atomically writes r to cachedDar and records its digest next to it.
// Every .dar entering the git cache goes through here.
func StoreDar(cachedDar string, r io.Reader) (string, error) {
	h := sha256.New()
	if err := utils.AtomicWriteFile(cachedDar, io.TeeReader(r, h)); err != nil {
		return "", err
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if err := utils.AtomicWriteFile(cachedDar+digestFileSuffix, strings.NewReader(digest+"\n")); err != nil {
		return "", err
	}
	return digest, nil
}

func storeDarFile(cachedDar, sourceDar string) (string, error) {
	in, err := os.Open(sourceDar)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	return StoreDar(cachedDar, in)
}

// verifyCachedDar returns the digest of cachedDar after checking it against the
// digest recorded by StoreDar. A .dar cached without a recorded digest is unverified.
func verifyCachedDar(cachedDar string) (string, error) {
	info, err := os.Stat(cachedDar)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", ErrDarNotCached
	}
	recorded, err := os.ReadFile(cachedDar + digestFileSuffix)
	if err != nil {
		return "", fmt.Errorf("%w: no recorded digest for %s", ErrCachedDarUnverified, cachedDar)
	}
	digest, err := FileDigest(cachedDar)
	if err != nil {
		return "", err
	}
	if expected := strings.TrimSpace(string(recorded)); digest != expected {
		return "", fmt.Errorf("%w: %s has digest %s but its recorded digest is %s", ErrCachedDarUnverified, cachedDar, digest, expected)
	}
	return digest, nil
}

func discardCachedDar(cachedDar string) {
	_ = os.Remove(cachedDar)
	_ = os.Remove(cachedDar + digestFileSuffix)
}

func cachedDarPath(config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) (string, error) {
	if config == nil || dep == nil || dep.Git.CloneURL == nil {
		return "", ErrDarNotCached
	}
	if dep.Git.Release {
		return config.CachePathForGitRelease(dep.Git.CloneURL, dep.Git.Ref, dep.Git.DarPath)
	}
	return config.CachePathForGitDependency(dep.Git.CloneURL, dep.Git.DarPath, dep.Git.Ref)
}

// CheckCachedDar returns nil when the cache holds the .dar for this dependency and it
// matches its recorded digest. The error is ErrDarNotCached when there is no usable
// file and wraps ErrCachedDarUnverified when the file can't be trusted.
func CheckCachedDar(config *assistantconfig.Config, dep *damlpackage.ParsedDarDependency) error {
	cachedDar, err := cachedDarPath(config, dep)
	if err != nil {
		return ErrDarNotCached
	}
	_, err = verifyCachedDar(cachedDar)
	return err
}

// reuseCachedDar returns the digest of a verified cached .dar. An unverified one is
// reported and discarded so that the caller fetches it again.
func reuseCachedDar(cachedDar string) (string, bool) {
	digest, err := verifyCachedDar(cachedDar)
	if err == nil {
		return digest, true
	}
	if errors.Is(err, ErrCachedDarUnverified) {
		_, _ = fmt.Fprintf(os.Stderr, "Discarding cached dar: %v\n", err)
		discardCachedDar(cachedDar)
	}
	return "", false
}

// PullDarExpecting pulls the dar and checks it against expectedDigest (for example the
// digest recorded in dpm.lock). On a mismatch the cached copy is discarded and fetched
// once more before failing. An empty expectedDigest skips the check.
func (p *GitDarPuller) PullDarExpecting(ctx context.Context, dep *damlpackage.ParsedDarDependency, expectedDigest string) (*PulledGitDar, error) {
	pulled, err := p.PullDar(ctx, dep)
	if err != nil || expectedDigest == "" || pulled.Digest == expectedDigest {
		return pulled, err
	}

	_, _ = fmt.Fprintf(os.Stderr, "Discarding cached dar: %s has digest %s, expected %s\n", pulled.DarFilePath, pulled.Digest, expectedDigest)
	discardCachedDar(pulled.DarFilePath)

	pulled, err = p.PullDar(ctx, dep)
	if err != nil {
		return nil, err
	}
	if pulled.Digest != expectedDigest {
		return nil, DigestMismatchError(gitparse.FormatGitYamlLine(dep.Git), expectedDigest, pulled.Digest)
	}
	return pulled, nil
}

// DigestMismatchError reports a git dependency whose .dar differs from the locked digest.
func DigestMismatchError(dependency, expected, got string) error {
	return fmt.Errorf(
		"git dependency %q has digest %s but %s expects %s; "+
			"if the dependency was changed on purpose, delete %s and run 'dpm versions --active' with %s=true to record the new digest",
		dependency, got, assistantconfig.DpmLockFileName, expected,
		assistantconfig.DpmLockFileName, assistantconfig.DpmLockfileEnabledEnvVar,
	)
}

// FileDigest returns the sha256 digest of the file at path, as "sha256:<hex>".
func FileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

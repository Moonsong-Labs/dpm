package packagelock

import (
	"fmt"
	"net/url"
	"strings"

	"daml.com/x/assistant/pkg/gitparse"
	"daml.com/x/assistant/pkg/gitpuller"
	"daml.com/x/assistant/pkg/utils/stringset"
)

func addGitDarToDiffableMap(m map[string]stringset.StringSet, u *url.URL) {
	k := gitparse.GitLockKey(u)
	if _, ok := m[k]; !ok {
		m[k] = make(stringset.StringSet)
	}
	m[k].Add(gitparse.GitRefFromURI(u))
}

// VerifyGitDigests checks every locked git .dar that has a digest against the file
// at its locked path.
func (l *PackageLock) VerifyGitDigests() error {
	for _, d := range l.Dars {
		if d == nil || d.URI == nil || d.URI.Scheme != "git" || d.Digest == "" {
			continue
		}
		digest, err := gitpuller.FileDigest(d.Path)
		if err != nil {
			return fmt.Errorf("git dependency %q: couldn't read locked dar: %w. Run 'dpm install package'", d.URI.String(), err)
		}
		if digest != d.Digest {
			return fmt.Errorf(
				"%w; if it wasn't, delete %s and run 'dpm install package' to fetch it again",
				gitpuller.DigestMismatchError(d.URI.String(), d.Digest, digest), d.Path,
			)
		}
	}
	return nil
}

// gitDigestKey identifies a locked git .dar by repository, path and resolved ref.
func gitDigestKey(u *url.URL) string {
	return gitparse.GitLockKey(u) + "@" + gitparse.GitRefFromURI(u)
}

func gitRefIgnorableForSync(key, ref string) bool {
	return strings.HasPrefix(key, "git://") && gitparse.GitRefIsMutable(ref)
}

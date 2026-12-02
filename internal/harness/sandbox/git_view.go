package sandbox

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type GitRepo struct {
	Name      string
	Commit    string
	MirrorDir string
}

func validGitRepoName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:\r\n\x00")
}

// PrepareGitView builds credential-free Git metadata for the repository binds.
func PrepareGitView(dataDir string, repos []GitRepo) (string, error) {
	if len(repos) == 0 {
		return "", nil
	}
	dir, err := os.MkdirTemp(dataDir, ".git-view-")
	if err != nil {
		return "", err
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(dir)
		}
	}()
	var safe strings.Builder
	safe.WriteString("[safe]\n")
	for _, repo := range repos {
		sha, err := hex.DecodeString(repo.Commit)
		if err != nil || (len(sha) != 20 && len(sha) != 32) || !validGitRepoName(repo.Name) {
			return "", fmt.Errorf("invalid Git view for %q", repo.Name)
		}
		local := filepath.Join(dir, repo.Name)
		for _, sub := range []string{"objects", "refs"} {
			if err := os.MkdirAll(filepath.Join(local, sub), 0o755); err != nil {
				return "", err
			}
		}
		for name, content := range map[string]string{
			"HEAD":        repo.Commit + "\n",
			"gitfile":     "gitdir: " + ContainerReadOnlyRoot + "/git/" + repo.Name + "\n",
			"config":      "[core]\n\tbare = false\n",
			"packed-refs": "",
		} {
			if name == "config" && len(sha) == 32 {
				content += "\trepositoryformatversion = 1\n[extensions]\n\tobjectFormat = sha256\n"
			}
			if err := os.WriteFile(filepath.Join(local, name), []byte(content), 0o644); err != nil {
				return "", err
			}
		}
		fmt.Fprintf(&safe, "\tdirectory = %q\n", ContainerReadOnlyRoot+"/repos/"+repo.Name)
	}
	if err := os.WriteFile(filepath.Join(dir, "safe.config"), []byte(safe.String()), 0o644); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return "", err
	}
	success = true
	return dir, nil
}

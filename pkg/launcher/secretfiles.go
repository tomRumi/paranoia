package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"agent_orchestrator/pkg/domain/environment"
)

// secretsDir is the host directory of one run's tool credentials.
func (w *Walls) secretsDir(name string) string { return filepath.Join(w.SecretsRoot, name) }

// writeSecretFiles writes the run's tool credentials for one start and returns the directory to mount at /run/secrets ("" when the run has none). The directory is made again from
// nothing on every start (a file the env no longer gives is gone), 0700, each file 0400, owned by this user: the container maps this user to the agent's uid (keep-id), so inside the
// run only the agent's processes read them, and on the host only this user and root. A value is never written outside a tmpfs (isTmpfs): a disk would keep it after the wake.
func (w *Walls) writeSecretFiles(name string, files map[string]string) (string, error) {
	if err := w.wipeSecretFiles(name); err != nil {
		return "", fmt.Errorf("the run's earlier tool credentials cannot be removed, so it is not started: %w", err)
	}
	if len(files) == 0 {
		return "", nil
	}
	if w.SecretsRoot == "" {
		return "", fmt.Errorf("the run's environment gives %d tool credential file(s), and this launcher has no tmpfs directory for them (AO_SECRETS_ROOT): refused", len(files))
	}
	if err := os.MkdirAll(w.SecretsRoot, 0o700); err != nil {
		return "", err
	}
	if err := isTmpfs(w.SecretsRoot); err != nil {
		return "", fmt.Errorf("tool credentials are written only to a tmpfs: %w", err)
	}
	dir := w.secretsDir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	for f, v := range files {
		if !environment.SecretFileName(f) {
			w.wipeSecretFiles(name)
			return "", fmt.Errorf("tool credential file name %q is not one plain file name", f)
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte(v), 0o400); err != nil {
			w.wipeSecretFiles(name)
			return "", fmt.Errorf("write the tool credential %s: %w", f, err)
		}
	}
	return dir, nil
}

// wipeSecretFiles removes the run's tool credentials (at its removal, after a start that failed, and before a start writes them again). An error is returned: a value left behind is
// reported, and a start refused, never assumed gone.
func (w *Walls) wipeSecretFiles(name string) error {
	if w.SecretsRoot == "" || !netNameRe.MatchString(name) {
		return nil
	}
	return os.RemoveAll(w.secretsDir(name))
}

// SweepSecrets removes the credential directories under SecretsRoot whose container does not exist and that are older than minAge (a start writes its directory just before podman
// creates the container, so a young one is never touched): what a crashed launcher or a lost Remove left. With dry set it only lists. Called where SweepNetworks is (`ao janitor`, the
// boot of serve). The names come back as "secrets <container name>".
func (w *Walls) SweepSecrets(ctx context.Context, minAge time.Duration, dry bool) ([]string, error) {
	if w.SecretsRoot == "" {
		return nil, nil
	}
	ents, err := os.ReadDir(w.SecretsRoot)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() || !netNameRe.MatchString(name) {
			continue
		}
		fi, err := e.Info()
		if err != nil || time.Since(fi.ModTime()) < minAge {
			continue
		}
		if _, rc, err := w.podRC(ctx, "container", "exists", name); err != nil || rc != 1 { // only "does not exist" frees it
			continue
		}
		gone = append(gone, "secrets "+name)
		if !dry {
			if err := w.wipeSecretFiles(name); err != nil {
				return gone, err
			}
		}
	}
	return gone, nil
}

package memory

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"agent_orchestrator/pkg/secrets"
)

// Provisioner makes a namespace usable: tokens in the vault, their digests in hms's token directory. The value of a token is made here, goes to the vault and nowhere else (it is
// never returned, logged or put on a command line); hms gets the sha256 only.
type Provisioner struct {
	Reader, Writer *secrets.Client // the broker's two roles
	Mount          string          // the vault mount of this product, "agent_orchestrator"
	// Dir is hms's token directory (HMS_TOKENS_DIR of ops/units/ao-hms.service). The broker owns it and writes the files itself; hms only reads them, through the directory's group
	// (ops/memory/install.sh: owner ao_broker, group ao_hms, mode 2750). hms refuses a file or directory that group or others may write, and skips dot names (its writers' temporary files).
	Dir string
	mu  sync.Mutex // one Ensure at a time: two writes of one file would share its temporary name
}

func digest(token string) string { h := sha256.Sum256([]byte(token)); return hex.EncodeToString(h[:]) }

// Ensure makes the namespace hold exactly the tokens asked for (TokensOf) and says which vault fields it had to make: a token missing in the vault is made and stored, then the token
// file is written from the vault's values. A token the vault holds but the list no longer names (an agent taken off a project) stays in the vault and leaves the file, which revokes it.
// Every step can be repeated: an interrupted run is finished by running it again, and a complete namespace changes nothing but rewrites the same file.
func (p *Provisioner) Ensure(ctx context.Context, ns string, want []Token) (made []string, err error) {
	if !ValidNamespace(ns) {
		return nil, fmt.Errorf("%q is not a namespace of this product", ns)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	path := "memory/" + ns
	cur, _, err := p.Reader.ReadEntryFresh(ctx, p.Mount, path)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return nil, fmt.Errorf("the vault entry of %s cannot be read: %w", ns, err)
	}
	file := map[string]Rights{}
	for _, t := range want {
		v, ok := cur[t.Field].(string)
		if !ok || v == "" {
			if v, err = newToken(); err != nil {
				return made, err
			}
			if _, err := secrets.SetField(ctx, p.Reader, p.Writer, p.Mount, path, t.Field, v); err != nil {
				return made, fmt.Errorf("the %s token of %s was not stored: %w", t.Field, ns, err)
			}
			made = append(made, t.Field)
		}
		file[digest(v)] = t.Rights
	}
	return made, p.writeFile(ns, file)
}

func newToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// tokenFile is hms's token file, version 1 (hms internal/access/access.go `file`; it refuses unknown fields).
type tokenFile struct {
	Version int               `json:"version"`
	Project string            `json:"project"`
	Tokens  map[string]Rights `json:"tokens"`
}

// writeFile replaces <Dir>/<ns>.json at once: the body goes to the dot-named `.<ns>.json.tmp` (hms skips it), is synced, and is renamed onto the file, so hms reads either the old file or the
// new one, never half of one. Mode 0640: hms reads it through the directory's group and refuses anything group-writable.
func (p *Provisioner) writeFile(ns string, tokens map[string]Rights) error {
	if p.Dir == "" {
		return errors.New("no memory token directory is configured (AO_MEMORY_TOKENS_DIR)")
	}
	body, err := json.Marshal(tokenFile{Version: 1, Project: ns, Tokens: tokens})
	if err != nil {
		return err
	}
	tmp, target := filepath.Join(p.Dir, "."+ns+".json.tmp"), filepath.Join(p.Dir, ns+".json")
	fail := func(err error) error {
		os.Remove(tmp)
		return fmt.Errorf("the token file of %s was not written: %w", ns, err)
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return fail(err)
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Chmod(0o640) // the umask may have taken the group's read
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		return fail(err)
	}
	return nil
}

// Remove revokes every token of the namespace at once: its token file goes, and hms then refuses each of them (a project's delete, pkg/broker purge.go). The vault entry is the
// caller's to delete. A namespace with no file is left as it is.
func (p *Provisioner) Remove(ns string) error {
	if !ValidNamespace(ns) {
		return fmt.Errorf("%q is not a namespace of this product", ns)
	}
	if p.Dir == "" {
		return errors.New("no memory token directory is configured (AO_MEMORY_TOKENS_DIR)")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.Remove(filepath.Join(p.Dir, ns+".json")); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("the token file of %s was not removed: %w", ns, err)
	}
	return nil
}

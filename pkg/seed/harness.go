package seed

// The harness trees: their hash, the one place a tree becomes a harness_versions row, and the proofs a release carries for them (v3 M3 §4.6).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TreeSHA256 hashes a directory tree (names, modes, contents) in a fixed order. Files are streamed, not loaded: a harness tree holds a 300 MB binary and readiness hashes it for every run.
func TreeSHA256(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintf(h, "%s\x00%o\x00%d\x00", rel, info.Mode().Perm(), info.Size())
		_, err = io.Copy(h, f)
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// execer is the part of a pgx pool or transaction a write (and its read-back) needs.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Proof is one entry of a release's harness-trees/PROOFS.json (ops/release-build.sh --prove, ci/harness-proof/prove-release.sh): the contract suite that passed on exactly the tree whose
// TreeSHA256 is TreeSHA256, run by the build box's CI for the release of Commit (version Release). Only an entry whose Result is "ALL PASS" proves anything.
type Proof struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	TreeSHA256  string `json:"tree_sha256"`
	Suite       string `json:"suite"`
	SuiteSHA256 string `json:"suite_sha256"`
	Result      string `json:"result"`
	Commit      string `json:"commit"`
	Release     string `json:"release"`
	RanAt       string `json:"ran_at"`
	// Always is the skills the harness lists with nothing delivered, measured by its suite (ci/harness-contract/skills.sh): the run page takes them out of what a run of this
	// tree reports (design v3 M4 §6.2). Kept on the row with the proof (harness_versions.proof), so a new CLI version with new built-ins needs no edit.
	Always []string `json:"always,omitempty"`
}

// ProofPass is the one result a proof counts with.
const ProofPass = "ALL PASS"

// ReadProofs reads a PROOFS.json (a JSON array of Proof). A file that is named and cannot be read or parsed is an error, never "no proofs".
func ReadProofs(path string) ([]Proof, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ps []Proof
	if err := json.Unmarshal(raw, &ps); err != nil {
		return nil, fmt.Errorf("%s is not a list of harness proofs: %w", path, err)
	}
	return ps, nil
}

// MatchProof finds the proof of a tree: an ALL PASS entry for this name and version whose tree_sha256 is the tree's hash (match). Without one, other is an entry for the same name and
// version that proved other bytes (the harness box names both hashes); both are nil when the proofs say nothing of this harness.
func MatchProof(proofs []Proof, name, version, sha string) (match, other *Proof) {
	for i := range proofs {
		p := &proofs[i]
		if p.Name != name || p.Version != version {
			continue
		}
		if p.TreeSHA256 == sha && p.Result == ProofPass {
			return p, nil
		}
		if other == nil && p.TreeSHA256 != "" && p.TreeSHA256 != sha {
			other = p
		}
	}
	return nil, other
}

// HarnessRecord is what recording a tree did: its hash, whether it may be used (contract_ok), and the proof it was matched with, or the proof of other bytes it was not.
type HarnessRecord struct {
	Name, Version, SHA string
	ContractOK         bool
	Proof, Mismatch    *Proof
	// KeptCurrent: current was asked for, but this tree is not proven, so the version that was current stays so ("" when none was, or current was not asked for)
	KeptCurrent string
}

// recordHarness is the ONE place a harness tree becomes a harness_versions row: its path, the hash of its files, its manifest, whether its contract test passed, and its proof. The same name and
// version again updates the row; a tree whose files changed loses its contract mark (and its proof) unless the test passed again (ok) or a proof matches the new bytes. A proof counts only
// when its tree_sha256 is the hash computed here (MatchProof); a proof of other bytes is kept on the row (the harness box says so) and proves nothing. The first version of a name becomes
// the current one; another only with current.
func recordHarness(ctx context.Context, q execer, name, version, dir string, manifest []byte, ok, current bool, proofs []Proof) (HarnessRecord, error) {
	sha, err := TreeSHA256(dir)
	if err != nil {
		return HarnessRecord{}, err
	}
	rec := HarnessRecord{Name: name, Version: version, SHA: sha}
	rec.Proof, rec.Mismatch = MatchProof(proofs, name, version, sha)
	ok = ok || rec.Proof != nil
	var proof []byte // NULL unless a proof for this name and version was given
	if p := rec.Proof; p != nil || rec.Mismatch != nil {
		if p == nil {
			p = rec.Mismatch
		}
		if proof, err = json.Marshal(p); err != nil {
			return rec, err
		}
	}
	if len(manifest) == 0 {
		manifest = []byte("{}")
	}
	// only a proven tree becomes current on request: an unproven one made current would take the mark from a proven version, and every run of that harness would be refused
	if current && !ok {
		var kept bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.harness_versions WHERE name=$1 AND version=$2 AND tree_sha256=$3 AND contract_ok_at IS NOT NULL)`, name, version, sha).Scan(&kept); err != nil {
			return rec, err
		}
		if !kept {
			current = false
			if err := q.QueryRow(ctx, `SELECT coalesce((SELECT version FROM ao.harness_versions WHERE name=$1 AND version<>$2 AND is_current), '')`, name, version).Scan(&rec.KeptCurrent); err != nil {
				return rec, err
			}
		}
	}
	if current {
		if _, err := q.Exec(ctx, `UPDATE ao.harness_versions SET is_current=false WHERE name=$1 AND version<>$2 AND is_current`, name, version); err != nil {
			return rec, err
		}
	}
	_, err = q.Exec(ctx, `INSERT INTO ao.harness_versions(name,version,path,tree_sha256,manifest,is_current,contract_ok_at,proof)
		VALUES ($1,$2,$3,$4,$5,$7 OR NOT EXISTS (SELECT 1 FROM ao.harness_versions WHERE name=$1 AND is_current),CASE WHEN $6 THEN now() END,$8::jsonb)
		ON CONFLICT (name,version) DO UPDATE SET path=EXCLUDED.path, tree_sha256=EXCLUDED.tree_sha256, manifest=EXCLUDED.manifest, is_current=ao.harness_versions.is_current OR $7,
			contract_ok_at=CASE WHEN ao.harness_versions.tree_sha256=EXCLUDED.tree_sha256 THEN coalesce(ao.harness_versions.contract_ok_at, CASE WHEN $6 THEN now() END) ELSE CASE WHEN $6 THEN now() END END,
			proof=CASE WHEN $8::jsonb IS NOT NULL THEN $8::jsonb WHEN ao.harness_versions.tree_sha256=EXCLUDED.tree_sha256 THEN ao.harness_versions.proof END`,
		name, version, dir, sha, manifest, ok, current, proof)
	if err != nil {
		return rec, err
	}
	// what the row now says (a same tree keeps the mark it had)
	err = q.QueryRow(ctx, `SELECT contract_ok_at IS NOT NULL FROM ao.harness_versions WHERE name=$1 AND version=$2`, name, version).Scan(&rec.ContractOK)
	return rec, err
}

// InstallHarness is `ao harness install DIR` (design 8.1): the directory holds manifest.json (name, version, the provider auth kinds it accepts), run, the binary and sockfwd; the tree is
// hashed and recorded. ok records that ci/harness-contract passed for this tree.
func InstallHarness(ctx context.Context, pool *pgxpool.Pool, dir string, ok, current bool) (name, version, sha string, err error) {
	r, err := InstallHarnessProof(ctx, pool, dir, ok, current, nil)
	return r.Name, r.Version, r.SHA, err
}

// InstallHarnessProof is InstallHarness with the proofs of a release (`--proof PROOFS.json`, ops/deploy.sh): the tree is proven when one of them is for exactly its bytes.
func InstallHarnessProof(ctx context.Context, pool *pgxpool.Pool, dir string, ok, current bool, proofs []Proof) (HarnessRecord, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return HarnessRecord{}, fmt.Errorf("a harness tree needs a manifest.json: %w", err)
	}
	var m struct {
		Name    string   `json:"name"`
		Version string   `json:"version"`
		Auth    []string `json:"auth"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.Name == "" || m.Version == "" || len(m.Auth) == 0 {
		return HarnessRecord{}, fmt.Errorf("manifest.json of %s must name the harness, its version and the provider auth kinds it accepts", dir)
	}
	if _, serr := os.Stat(filepath.Join(dir, "run")); serr != nil {
		return HarnessRecord{}, fmt.Errorf("a harness tree needs its entry point %s/run: %w", dir, serr)
	}
	return recordHarness(ctx, pool, m.Name, m.Version, dir, raw, ok, current, proofs)
}

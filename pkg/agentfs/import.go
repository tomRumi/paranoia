package agentfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/store"
)

// Importer turns `evidence` rows that name a file in a run's /outbox (attach_evidence wrote `outbox_path`; the broker never reads agent files) into artifacts: the file is read
// through agentfs, stored content-addressed under Files, and the row gets its artifact_id. A file that is refused (escapes the outbox, is not a regular file, is too big) is
// recorded on the row in words and never retried; the evidence stays, without a file.
type Importer struct {
	DB      *pgxpool.Pool
	RunDir  string // <RunDir>/<container name>/outbox is a run's outbox on the host
	Files   string // content-addressed store: <Files>/<sha[0:2]>/<sha>
	MaxFile int64  // default 10 MB
}

func (im *Importer) max() int64 {
	if im.MaxFile > 0 {
		return im.MaxFile
	}
	return 10 << 20
}

// Run imports on NOTIFY ao_evidence and every few seconds until ctx ends.
func (im *Importer) Run(ctx context.Context) {
	wake := make(chan struct{}, 1)
	go store.Listen(ctx, im.DB, "ao_evidence", func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		im.Pending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}

type pending struct {
	id                   int64
	container, rel, kind string
}

// Pending imports every evidence row that still waits for its file and returns how many it finished (imported or refused).
func (im *Importer) Pending(ctx context.Context) (int, error) {
	rows, err := im.DB.Query(ctx, `SELECT e.id, r.container_name, e.outbox_path, e.kind FROM ao.evidence e JOIN ao.runs r ON r.id=e.run_id WHERE e.artifact_id IS NULL AND e.outbox_path IS NOT NULL ORDER BY e.id LIMIT 50`)
	if err != nil {
		return 0, err
	}
	var todo []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.container, &p.rel, &p.kind); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, p)
	}
	rows.Close()
	done := 0
	for _, p := range todo {
		if err := im.one(ctx, p); err != nil {
			continue // the database could not be written: tried again at the next round
		}
		done++
	}
	return done, nil
}

func (im *Importer) one(ctx context.Context, p pending) error {
	tmp, sum, name, mime, size, ferr := im.stage(p)
	defer os.Remove(tmp)          // "" or a file already moved into place: nothing to remove
	if errors.Is(ferr, errHost) { // the artifact store is not usable now (a full or missing disk): the file is fine, the row keeps its path, and the next round tries again
		return ferr
	}
	if ferr != nil {
		_, err := im.DB.Exec(ctx, `UPDATE ao.evidence SET outbox_path=NULL, body=coalesce(body||E'\n','')||$2 WHERE id=$1`, p.id, "[the file was not imported: "+refusal(ferr)+"]")
		return err
	}
	tx, err := im.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.ShareFiles(ctx, tx); err != nil {
		return err
	}
	if err := store.PlaceFile(tmp, im.Files, sum); err != nil {
		return fmt.Errorf("%w: %v", errHost, err)
	}
	var art int64
	if err := tx.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,$2,$3,$4) ON CONFLICT (sha256) DO UPDATE SET created_at=now() RETURNING id`, sum, name, mime, size).Scan(&art); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.evidence SET artifact_id=$2 WHERE id=$1`, p.id, art); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// stage reads the file through agentfs into a temporary file of the store and names it by its hash; a file it returns is the caller's to place or remove. Nothing of the path the agent gave is used on the host except as an
// argument of os.Root.
func (im *Importer) stage(p pending) (staged, sum, name, mime string, size int64, err error) {
	tree, err := Open(filepath.Join(im.RunDir, p.container, "outbox"))
	if err != nil {
		return "", "", "", "", 0, err
	}
	defer tree.Close()
	if err := os.MkdirAll(im.Files, 0o755); err != nil {
		return "", "", "", "", 0, fmt.Errorf("%w: %v", errHost, err)
	}
	tmp, err := os.CreateTemp(im.Files, "imp-*")
	if err != nil {
		return "", "", "", "", 0, fmt.Errorf("%w: %v", errHost, err)
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	head := &headBuf{}
	size, err = tree.Copy(multi{tmp, h, head}, p.rel, im.max())
	tmp.Close()
	if err != nil {
		return "", "", "", "", 0, err
	}
	if size == 0 {
		return "", "", "", "", 0, fmt.Errorf("the file is empty")
	}
	sum = hex.EncodeToString(h.Sum(nil))
	// the type is what the bytes say, never the name or the kind the agent claimed; a kind that has a type (evidence.Typed) takes only a file of it, and a file of another type is refused before it is stored
	mime = strings.SplitN(http.DetectContentType(head.b), ";", 2)[0]
	if t, typed := evidence.Typed[p.kind]; typed && !slices.Contains(t.Mimes, mime) {
		return "", "", "", "", 0, &wrongType{fmt.Sprintf("%s is %s, not %s", p.rel, mime, t.What)}
	}
	// whether the file may be shown inline is decided when it is served (store.Sniff: anything that could run in a browser is a download)
	return tmp.Name(), sum, filepath.Base(p.rel), mime, size, nil
}

// errHost marks a failure of the host's own artifact store, as opposed to a refusal of the file: only a refusal ends an evidence row's import.
var errHost = errors.New("the artifact store cannot be written")

// wrongType is a file whose bytes are not of the type its evidence kind needs; its words are what the agent reads.
type wrongType struct{ words string }

func (w *wrongType) Error() string { return w.words }

// refusal turns an error into the words stored on the evidence row.
func refusal(err error) string {
	var wt *wrongType
	switch {
	case errors.As(err, &wt):
		return wt.words
	case errors.Is(err, ErrNotRegular):
		return "it is not a regular file"
	case errors.Is(err, ErrTooBig):
		return "it is too big"
	case errors.Is(err, ErrEscapes):
		return "its path leaves the run's outbox"
	}
	return "it could not be read"
}

type multi []interface{ Write([]byte) (int, error) }

func (m multi) Write(p []byte) (int, error) {
	for _, w := range m {
		if _, err := w.Write(p); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

type headBuf struct{ b []byte }

func (h *headBuf) Write(p []byte) (int, error) {
	if room := 512 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

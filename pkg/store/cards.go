package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
)

// Cards holds the shared writes of the board that are not engine commands: new card, edit, comment, priority, backlog list, attachment.
// Every write also writes a history row, in the same transaction.
type Cards struct {
	DB      *pgxpool.Pool
	Files   string // directory of content-addressed attachments
	MaxFile int64  // bytes; default 10 MiB
}

// NewCard is the input of CreateCard.
type NewCard struct {
	Project  string
	Title    string
	Body     string
	Scope    string   // the scope text (optional); written with the card in the same transaction through WriteScope, so its history row is the card page's
	Criteria []string // acceptance criteria, one row each (optional); written in the same transaction, in this order (AddCriterion)
	Tags     []string // tag names (optional); written in the same transaction (AddTags)
	List     string   // qualified or later
	By       contract.ActorID
	Run      int64 // the run that made it (0: a person); its history row names it
	// Also writes what belongs to the card, in its transaction: its error leaves no card.
	Also func(ctx context.Context, tx pgx.Tx, card int64) error
}

// ErrInput is returned for input the user can fix; its text is shown as is.
type ErrInput string

func (e ErrInput) Error() string { return string(e) }

// Words turns a refusal of the data (a trigger raising SQLSTATE AO422, migration 0705: the system project takes no cards and is never active, a project has its env) into
// an ErrInput carrying the database's own sentence; any other error is returned as it is. Every writer passes its error through here, so a rule kept by the data reads the
// same on every path.
func Words(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "AO422" {
		return ErrInput(pe.Message)
	}
	return err
}

// CreateCard adds a card to the Backlog of a project and returns its key (PREFIX-n).
func (s *Cards) CreateCard(ctx context.Context, in NewCard) (string, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return "", ErrInput("Add a title first.")
	}
	if len(in.Title) > 200 {
		return "", ErrInput("The title is longer than 200 characters.")
	}
	if in.List != "later" {
		in.List = "qualified"
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var id int64
	var key string
	err = tx.QueryRow(ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 AND archived_at IS NULL RETURNING id, prefix, next_card_no-1 AS no)
		INSERT INTO ao.cards(project_id,no,title,body_md,stage_key,backlog_list,created_by) SELECT id,no,$2,$3,'backlog',$4,$5 FROM n RETURNING id,
		(SELECT prefix||'-'||no FROM n)`, in.Project, in.Title, in.Body, in.List, int64(in.By)).Scan(&id, &key)
	if err == pgx.ErrNoRows {
		return "", ErrInput("That project does not exist.")
	} else if err != nil {
		return "", Words(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary) SELECT $1,'card','card.created',project_id,id,nullif($3,0),'created the card in the backlog' FROM ao.cards WHERE id=$2`, int64(in.By), id, in.Run); err != nil {
		return "", err
	}
	if in.Scope != "" {
		var project int64
		if err := tx.QueryRow(ctx, `SELECT project_id FROM ao.cards WHERE id=$1`, id).Scan(&project); err != nil {
			return "", err
		}
		if _, err := WriteScope(ctx, tx, ScopeWrite{CardID: id, ProjectID: project, Scope: in.Scope, Actor: in.By, Kind: "card", RunID: in.Run}); err != nil {
			return "", err
		}
	}
	for _, text := range in.Criteria {
		if strings.TrimSpace(text) == "" {
			continue
		}
		if _, err := AddCriterion(ctx, tx, id, Writer{Actor: int64(in.By), Kind: "card", RunID: in.Run}, text); err != nil {
			return "", err
		}
	}
	if err := AddTags(ctx, tx, id, Writer{Actor: int64(in.By), Kind: "card", RunID: in.Run}, in.Tags); err != nil {
		return "", err
	}
	if in.Also != nil {
		if err := in.Also(ctx, tx, id); err != nil {
			return "", err
		}
	}
	return key, Words(tx.Commit(ctx))
}

func (s *Cards) cardID(ctx context.Context, tx pgx.Tx, key string) (int64, int64, error) {
	var id, project int64
	i := strings.LastIndexByte(key, '-')
	if i < 0 {
		return 0, 0, ErrInput("No such card.")
	}
	no, err := strconv.ParseInt(key[i+1:], 10, 32)
	if err != nil {
		return 0, 0, ErrInput("No such card.")
	}
	err = tx.QueryRow(ctx, `SELECT c.id, c.project_id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix=$1 AND c.no=$2 FOR UPDATE OF c`, key[:i], no).Scan(&id, &project)
	if err == pgx.ErrNoRows {
		return 0, 0, ErrInput("No such card.")
	}
	return id, project, err
}

// MaxScope is the longest scope, in characters, that either writer may save (the owner's form and the architect's write_scope; the broker's tool schema uses it too).
const MaxScope = 20000

// ScopeWrite is one write to a card's scope. Kind is the history kind of the writer ("card" for a person, "run" for an agent's run, which then names its RunID).
type ScopeWrite struct {
	CardID, ProjectID int64
	Scope             string
	Actor             contract.ActorID
	Kind              string
	RunID             int64
}

// WriteScope is the one place a scope is written, inside the caller's transaction: it locks the card's row, reads the text there, and when the new text differs updates it and adds a history row
// (card.scope_edited) that keeps the previous text in "before" and the new in "after", attributed to the writer. A write that leaves the scope as it was adds no row. It reports whether it changed.
func WriteScope(ctx context.Context, tx pgx.Tx, w ScopeWrite) (bool, error) {
	if n := utf8.RuneCountInString(w.Scope); n > MaxScope {
		return false, ErrInput(fmt.Sprintf("The scope is too long: %d characters, the limit is %d.", n, MaxScope))
	}
	var prev string
	if err := tx.QueryRow(ctx, `SELECT coalesce(scope_md,'') FROM ao.cards WHERE id=$1 FOR UPDATE`, w.CardID).Scan(&prev); err != nil {
		return false, err
	}
	if prev == w.Scope {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET scope_md=$2, updated_at=now() WHERE id=$1`, w.CardID, w.Scope); err != nil {
		return false, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary,before,after) VALUES ($1,$2,'card.scope_edited',NULLIF($3,0),$4,NULLIF($5,0),'edited the scope',jsonb_build_object('scope_md',$6::text),jsonb_build_object('scope_md',$7::text))`,
		int64(w.Actor), w.Kind, w.ProjectID, w.CardID, w.RunID, prev, w.Scope)
	return err == nil, err
}

// Edit changes title and notes, and the scope when one is given (nil leaves it; see WriteScope). The "edited the title or notes" row is written only when one of them changed.
func (s *Cards) Edit(ctx context.Context, key, title, body string, scope *string, by contract.ActorID) error {
	return s.edit(ctx, key, &title, &body, scope, nil, by, false)
}

// EditBacklog is Edit for a triage (the deputy-owner's): title, notes and tags, and only of a card that waits in a Backlog, checked in the transaction that writes (inBacklog). A nil field
// stays as it is; tags, when given, are the card's whole list (empty: none).
func (s *Cards) EditBacklog(ctx context.Context, key string, title, body *string, tags *[]string, by contract.ActorID) error {
	return s.edit(ctx, key, title, body, nil, tags, by, true)
}

func (s *Cards) edit(ctx context.Context, key string, newTitle, newBody, scope *string, tags *[]string, by contract.ActorID, backlogOnly bool) error {
	if newTitle != nil && strings.TrimSpace(*newTitle) == "" {
		return ErrInput("The title cannot be empty.")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	if backlogOnly {
		if err := inBacklog(ctx, tx, id, key); err != nil {
			return err
		}
	}
	var oldTitle, oldBody string
	if err := tx.QueryRow(ctx, `SELECT title, body_md FROM ao.cards WHERE id=$1 FOR UPDATE`, id).Scan(&oldTitle, &oldBody); err != nil {
		return err
	}
	title, body := oldTitle, oldBody
	if newTitle != nil {
		title = strings.TrimSpace(*newTitle)
	}
	if newBody != nil {
		body = *newBody
	}
	if title != oldTitle || body != oldBody {
		if _, err := tx.Exec(ctx, `UPDATE ao.cards SET title=$2, body_md=$3, updated_at=now() WHERE id=$1`, id, title, body); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card','card.edited',$2,$3,'edited the title or notes')`, int64(by), project, id); err != nil {
			return err
		}
	}
	if tags != nil {
		if err := tagCard(ctx, tx, id, Writer{Actor: int64(by), Kind: "card"}, *tags, nil, true); err != nil {
			return err
		}
	}
	if scope != nil {
		if _, err := WriteScope(ctx, tx, ScopeWrite{CardID: id, ProjectID: project, Scope: *scope, Actor: by, Kind: "card"}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Comment adds a comment as a history row of kind comment.
func (s *Cards) Comment(ctx context.Context, key, text string, by contract.ActorID) error {
	return s.CommentFrom(ctx, key, text, by, 0)
}

// CommentFrom is Comment written by a run (0: a person): the history row names the run.
func (s *Cards) CommentFrom(ctx context.Context, key, text string, by contract.ActorID, run int64) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return ErrInput("Write a comment first.")
	}
	if len(text) > 20000 {
		return ErrInput("The comment is too long.")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,run_id,summary) VALUES ($1,'comment','card.comment',$2,$3,nullif($5,0),$4)`, int64(by), project, id, text, run); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetPriority sets low, normal or high.
func (s *Cards) SetPriority(ctx context.Context, key, prio string, by contract.ActorID) error {
	return s.setPriority(ctx, key, prio, by, false)
}

// SetPriorityBacklog is SetPriority for a triage: only a card that waits in a Backlog, checked in the transaction that writes.
func (s *Cards) SetPriorityBacklog(ctx context.Context, key, prio string, by contract.ActorID) error {
	return s.setPriority(ctx, key, prio, by, true)
}

// inBacklog refuses a card that is not waiting in a Backlog (in a stage, running or blocked: the workflow's). The caller holds the card's row lock (cardID), so the card cannot move between
// this look and its write. BacklogProject is the same rule read without a write, for the policy.
func inBacklog(ctx context.Context, tx pgx.Tx, id int64, key string) error {
	var stage, state string
	if err := tx.QueryRow(ctx, `SELECT stage_key, state FROM ao.cards WHERE id=$1`, id).Scan(&stage, &state); err != nil {
		return err
	}
	if stage != "backlog" || state != "idle" {
		return ErrInput(notBacklog(key))
	}
	return nil
}

func notBacklog(key string) string {
	return "Only a card waiting in the backlog can be triaged: " + key + " is in a stage the workflow owns."
}

func (s *Cards) setPriority(ctx context.Context, key, prio string, by contract.ActorID, backlogOnly bool) error {
	if prio != "low" && prio != "normal" && prio != "high" {
		return ErrInput("Priority must be low, normal or high.")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	if backlogOnly {
		if err := inBacklog(ctx, tx, id, key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET priority=$2, updated_at=now() WHERE id=$1`, id, prio); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card','card.priority',$2,$3,$4)`, int64(by), project, id, "set the priority to "+prio); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BacklogProject is the slug of the project whose Backlog holds the card, and a refusal in words when there is no such card or it is not waiting in the Backlog (in a stage, running or
// blocked): the cards a triage may edit, rank and move between the Backlog lists are these, the board's own tiles for them (SetList holds the same rule).
func (s *Cards) BacklogProject(ctx context.Context, key string) (string, error) {
	i := strings.LastIndexByte(key, '-')
	if i < 0 {
		return "", ErrInput("No such card.")
	}
	var slug, stage, state string
	err := s.DB.QueryRow(ctx, `SELECT p.slug, c.stage_key, c.state FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix=$1 AND c.no=$2::int`, key[:i], key[i+1:]).Scan(&slug, &stage, &state)
	if err == pgx.ErrNoRows {
		return "", ErrInput("No such card.")
	}
	if err != nil {
		return "", err
	}
	if stage != "backlog" || state != "idle" {
		return "", ErrInput(notBacklog(key))
	}
	return slug, nil
}

// SetList moves a Backlog card between Qualified and Keep for later. role is the mover's role (User.MoveRole): "" is a login that only reads, refused here, so no route can reach the
// write without it.
func (s *Cards) SetList(ctx context.Context, key, list string, by contract.ActorID, role string) error {
	if role == "" {
		return contract.Refuse(403, "you may not change cards")
	}
	if list != "qualified" && list != "later" {
		return ErrInput("Unknown backlog list.")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	var closed bool
	if err := tx.QueryRow(ctx, `SELECT backlog_list='closed' FROM ao.cards WHERE id=$1`, id).Scan(&closed); err != nil {
		return err
	}
	if closed {
		return contract.Refuse(409, "%s is closed. Reopen it first.", key)
	}
	ct, err := tx.Exec(ctx, `UPDATE ao.cards SET backlog_list=$2, updated_at=now() WHERE id=$1 AND state='idle' AND stage_key='backlog'`, id, list)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrInput("Only a card in the backlog can change its list.")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card','card.list',$2,$3,$4)`, int64(by), project, id, "moved the card to "+map[string]string{"qualified": "Qualified", "later": "Keep for later"}[list]); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Sniff finds what a file is from its bytes, never from what the sender called it (design 20, artifacts). It returns the stored type and whether the type
// is allowed as an attachment: png, jpeg, gif, webp, pdf and plain text. Anything that could run in a browser (html, svg, xml, script) is not allowed, whatever the
// name or the claimed type says.
func Sniff(head []byte, name string) (mime string, ok bool) {
	if len(head) > 512 {
		head = head[:512]
	}
	base := strings.TrimSpace(strings.SplitN(http.DetectContentType(head), ";", 2)[0])
	switch base {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		return base, true
	case "text/plain":
		low := strings.ToLower(string(head))
		switch strings.ToLower(filepath.Ext(name)) {
		case ".svg", ".html", ".htm", ".xhtml", ".xml", ".js", ".mjs", ".css":
			return base, false
		}
		for _, bad := range []string{"<svg", "<script", "<html", "<!doctype", "<?xml"} {
			if strings.Contains(low, bad) {
				return base, false
			}
		}
		return "text/plain; charset=utf-8", true
	}
	return base, false
}

// MaxUpload is the size cap of one stored file: Cards.MaxFile, else 10 MiB.
func (s *Cards) MaxUpload() int64 {
	if s.MaxFile > 0 {
		return s.MaxFile
	}
	return 10 << 20
}

// checkSize is the one size rule of a file before it is stored.
func (s *Cards) checkSize(name string, size int64) error {
	if size > s.MaxUpload() {
		return ErrInput(fmt.Sprintf("The file %s is larger than %d MB.", name, s.MaxUpload()>>20))
	}
	if size == 0 {
		return ErrInput("The file " + name + " is empty.")
	}
	return nil
}

// CheckUpload applies the size and type limits to a file before anything is stored or created: a new card with a bad file must create nothing.
func (s *Cards) CheckUpload(name string, size int64, head []byte) error {
	if err := s.checkSize(name, size); err != nil {
		return err
	}
	if _, ok := Sniff(head, name); !ok {
		return ErrInput("That file type is not allowed (" + name + "). Attach an image (png, jpeg, gif, webp), a PDF or a plain text file.")
	}
	return nil
}

// isImage says whether a type Sniff found is a picture a person may send (png, jpeg, gif, webp).
func isImage(mime string) bool { return strings.HasPrefix(mime, "image/") }

// notImage is the refusal of a file that is no picture, in words.
func notImage(name string) error {
	return ErrInput("That file type is not allowed (" + name + "). Attach a picture (png, jpeg, gif, webp).")
}

// CheckImage is CheckUpload for pictures only (a chat message): the same size cap, and the type found from the bytes must be a picture.
func (s *Cards) CheckImage(name string, size int64, head []byte) error {
	if err := s.checkSize(name, size); err != nil {
		return err
	}
	if mime, ok := Sniff(head, name); !ok || !isImage(mime) {
		return notImage(name)
	}
	return nil
}

// Path is where the artifact with this sha256 lies on disk.
func (s *Cards) Path(sha string) string { return filepath.Join(s.Files, sha[:2], sha) }

// Attach stores a file content-addressed and links it to the card as evidence of kind attachment. The type is found from the bytes; size and type are
// limited here, on the server, whatever the page did. It returns the stored type. claimed is what the sender said and is not trusted.
func (s *Cards) Attach(ctx context.Context, key, name, claimed string, r io.Reader, by contract.ActorID) (string, error) {
	return s.AttachDetected(ctx, key, name, claimed, r, by)
}

// stored is a file taken for the artifact store: its name, content hash, type found from the bytes, size, and where it waits until its row is written.
type stored struct {
	name, sum, mime, tmp string
	n                    int64
}

// put copies r into a waiting file of the artifact store: it keeps at most maxFile bytes, finds the type from the bytes (Sniff), and keeps the file only when allow
// accepts the type, so a refused file leaves nothing behind. The caller removes f.tmp; artifact moves it into place. refuse words a refusal.
func (s *Cards) put(name string, r io.Reader, allow func(mime string) bool, refuse func(name string) error) (f stored, err error) {
	max := s.MaxUpload()
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == "/" {
		return stored{}, ErrInput("The file has no name.")
	}
	tmp, err := os.CreateTemp(s.Files, "up-*")
	if err != nil {
		return stored{}, err
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	head := make([]byte, 0, 512)
	n, err := io.Copy(io.MultiWriter(tmp, h, &headWriter{b: &head}), io.LimitReader(r, max+1))
	tmp.Close()
	if err != nil {
		return stored{}, err
	}
	if n > max {
		return stored{}, ErrInput(fmt.Sprintf("The file is larger than %d MB.", max>>20))
	}
	if n == 0 {
		return stored{}, ErrInput("The file is empty.")
	}
	mime, ok := Sniff(head, name)
	if !ok || !allow(mime) {
		return stored{}, refuse(name)
	}
	return stored{name: name, sum: hex.EncodeToString(h.Sum(nil)), mime: mime, tmp: tmp.Name(), n: n}, nil
}

// artifact moves the file into place and writes its row in ao.artifacts (one per content), both in tx. A file stored again counts as new for the mover.
func (s *Cards) artifact(ctx context.Context, tx pgx.Tx, f stored) (int64, error) {
	if err := ShareFiles(ctx, tx); err != nil {
		return 0, err
	}
	if err := PlaceFile(f.tmp, s.Files, f.sum); err != nil {
		return 0, err
	}
	var art int64
	err := tx.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,$2,$3,$4) ON CONFLICT (sha256) DO UPDATE SET created_at=now() RETURNING id`, f.sum, f.name, f.mime, f.n).Scan(&art)
	return art, err
}

// PutImage stores a picture content-addressed, like an attachment of a card, and returns its artifact and the type found from its bytes. It is for what is not linked to a card
// (a chat message); the caller links the artifact. Size and type are limited as for an attachment, and only a picture is accepted.
func (s *Cards) PutImage(ctx context.Context, name string, r io.Reader) (int64, string, error) {
	f, err := s.put(name, r, isImage, notImage)
	if err != nil {
		return 0, "", err
	}
	defer os.Remove(f.tmp)
	var art int64
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) (err error) {
		art, err = s.artifact(ctx, tx, f)
		return err
	})
	return art, f.mime, err
}

// AttachDetected: see Attach.
func (s *Cards) AttachDetected(ctx context.Context, key, name, claimed string, r io.Reader, by contract.ActorID) (string, error) {
	f, err := s.put(name, r, func(string) bool { return true }, func(string) error {
		return ErrInput("That file type is not allowed. Attach an image (png, jpeg, gif, webp), a PDF or a plain text file.")
	})
	if err != nil {
		return "", err
	}
	defer os.Remove(f.tmp)
	name = f.name
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return "", err
	}
	art, err := s.artifact(ctx, tx, f)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.evidence(card_id,kind,title,artifact_id,created_by) VALUES ($1,'attachment',$2,$3,$4)`, id, name, art, int64(by)); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card','card.attached',$2,$3,$4)`, int64(by), project, id, "attached "+name); err != nil {
		return "", err
	}
	return f.mime, tx.Commit(ctx)
}

// headWriter keeps the first 512 bytes of what passes through, for Sniff.
type headWriter struct{ b *[]byte }

func (w *headWriter) Write(p []byte) (int, error) {
	if room := 512 - len(*w.b); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		*w.b = append(*w.b, p[:room]...)
	}
	return len(p), nil
}

// BlockedTag is the tag of a Blocked card's block (INFRA, AGENT, OWNER ...); "" when the card is not Blocked.
func BlockedTag(ctx context.Context, q Querier, card int64) (string, error) {
	var tag string
	err := q.QueryRow(ctx, `SELECT coalesce(blocked_tag,'') FROM ao.cards WHERE id=$1`, card).Scan(&tag)
	return tag, err
}

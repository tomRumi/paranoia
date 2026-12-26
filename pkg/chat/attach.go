package chat

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// MaxImages is how many pictures one message carries. The size of one is the card attachments' cap (store.Cards.MaxFile), which a chat shares: one store, one cap.
const MaxImages = 5

// Upload is a file the owner sent with a message.
type Upload struct {
	Name string
	Size int64
	Open func() (io.ReadCloser, error)
}

// Attachment is a picture of a message as the thread lists it: n is its place (from 1), sha the content hash that names it in the artifact store (/artifacts/<sha> serves it).
type Attachment struct {
	N          int
	Name, Mime string
	SHA        string
}

// picture is an upload that is in the artifact store.
type picture struct {
	art  int64
	name string
}

// check says in words whether the uploads may be sent: no more than MaxImages, each a picture by its bytes and within the cap. Nothing is stored here.
func (c *Chats) check(ups []Upload) error {
	if len(ups) == 0 {
		return nil
	}
	if c.Files == nil {
		return fmt.Errorf("this app has no store for pictures, so a message cannot carry one")
	}
	if len(ups) > MaxImages {
		return fmt.Errorf("a message carries at most %d pictures", MaxImages)
	}
	for _, u := range ups {
		f, err := u.Open()
		if err != nil {
			return fmt.Errorf("the picture %s cannot be read: %w", u.Name, err)
		}
		head := make([]byte, 512)
		n, _ := io.ReadFull(f, head)
		f.Close()
		if err := c.Files.CheckImage(u.Name, u.Size, head[:n]); err != nil {
			return err
		}
	}
	return nil
}

// take puts the uploads in the artifact store, in order, after check has passed them.
func (c *Chats) take(ctx context.Context, ups []Upload) ([]picture, error) {
	if err := c.check(ups); err != nil {
		return nil, err
	}
	var out []picture
	for _, u := range ups {
		f, err := u.Open()
		if err != nil {
			return nil, fmt.Errorf("the picture %s cannot be read: %w", u.Name, err)
		}
		art, _, err := c.Files.PutImage(ctx, u.Name, f)
		f.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, picture{art: art, name: u.Name})
	}
	return out, nil
}

// link ties the pictures to the message, in order.
func link(ctx context.Context, tx pgx.Tx, msg int64, pics []picture) error {
	for i, p := range pics {
		if _, err := tx.Exec(ctx, `INSERT INTO ao.message_attachments(message_id, n, artifact_id, file_name) VALUES ($1,$2,$3,$4)`, msg, i+1, p.art, p.name); err != nil {
			return err
		}
	}
	return nil
}

// attachments are the pictures of the messages, by message id, in order.
func (c *Chats) attachments(ctx context.Context, msgs ...int64) (map[int64][]Attachment, error) {
	rows, err := c.R.DB.Query(ctx, `SELECT m.message_id, m.n, m.file_name, a.mime, a.sha256 FROM ao.message_attachments m JOIN ao.artifacts a ON a.id=m.artifact_id WHERE m.message_id = ANY($1) ORDER BY m.message_id, m.n`, msgs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Attachment{}
	for rows.Next() {
		var id int64
		var a Attachment
		if err := rows.Scan(&id, &a.N, &a.Name, &a.Mime, &a.SHA); err != nil {
			return nil, err
		}
		out[id] = append(out[id], a)
	}
	return out, rows.Err()
}

// wakeAttachments are the message's pictures as a wake is given them: where each lies in the artifact store.
func (c *Chats) wakeAttachments(ctx context.Context, msg int64) ([]contract.Attachment, error) {
	if c.Files == nil {
		return nil, nil
	}
	m, err := c.attachments(ctx, msg)
	if err != nil {
		return nil, err
	}
	var out []contract.Attachment
	for _, a := range m[msg] {
		out = append(out, contract.Attachment{Name: a.Name, Mime: a.Mime, Path: c.Files.Path(a.SHA)})
	}
	return out, nil
}

// insertMessage stores the user's message once per client key, with its pictures. A key stored already is the same message (dup true) and gets no picture twice.
func (c *Chats) insertMessage(ctx context.Context, chatID, by int64, key, text string, page *PageRef, pics []picture) (id int64, dup bool, err error) {
	tx, err := c.R.DB.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockChat(ctx, tx, chatID); err != nil {
		return 0, false, err
	}
	id, dup, err = addMessage(ctx, tx, chatID, by, key, text, page, pics)
	if err != nil || dup {
		return id, dup, err
	}
	return id, false, tx.Commit(ctx)
}

// addMessage writes the user's message into the transaction that holds the session's lock. Writing in an ended session opens it again, in the same transaction.
func addMessage(ctx context.Context, tx pgx.Tx, chatID, by int64, key, text string, page *PageRef, pics []picture) (id int64, dup bool, err error) {
	var archived string
	err = tx.QueryRow(ctx, `SELECT p.slug FROM ao.chats ch JOIN ao.projects p ON p.id=ch.project_id WHERE ch.id=$1 AND p.archived_at IS NOT NULL`, chatID).Scan(&archived)
	if err == nil {
		return 0, false, fmt.Errorf("this session is about the project %s, which is archived: it can be read, not written in", archived)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO ao.messages(chat_id, role, body, client_key, created_by, page) VALUES ($1,'user',$2,$3,$4,$5) ON CONFLICT (chat_id, client_key) DO NOTHING RETURNING id`,
		chatID, text, key, by, page).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id, err = stored(ctx, tx, chatID, key, text, pics)
		return id, true, err
	} else if err != nil {
		return 0, false, err
	}
	if err := reopen(ctx, tx, chatID); err != nil {
		return 0, false, err
	}
	return id, false, link(ctx, tx, id, pics)
}

// ErrChanged refuses a send that repeats a stored key with another text or other pictures: the earlier send arrived although the browser was told nothing, and the form was edited since.
var ErrChanged = errors.New("your earlier send had arrived: it is above. What you changed since was not sent; press Send to send it as a new message")

// stored is the message kept under the key: its id when it is the one sent now, else ErrChanged.
func stored(ctx context.Context, tx pgx.Tx, chatID int64, key, text string, pics []picture) (id int64, err error) {
	arts := []int64{}
	for _, p := range pics {
		arts = append(arts, p.art)
	}
	var same bool
	err = tx.QueryRow(ctx, `SELECT m.id, m.body=$3 AND
		ARRAY(SELECT a.sha256 FROM ao.message_attachments x JOIN ao.artifacts a ON a.id=x.artifact_id WHERE x.message_id=m.id ORDER BY x.n) =
		ARRAY(SELECT a.sha256 FROM unnest($4::bigint[]) WITH ORDINALITY u(art, n) JOIN ao.artifacts a ON a.id=u.art ORDER BY u.n)
		FROM ao.messages m WHERE m.chat_id=$1 AND m.client_key=$2`, chatID, key, text, arts).Scan(&id, &same)
	if err == nil && !same {
		err = ErrChanged
	}
	return id, err
}

// withAttachments gives each message its pictures.
func (c *Chats) withAttachments(ctx context.Context, ms []Message) error {
	var ids []int64
	for _, m := range ms {
		if m.Role == "user" {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	by, err := c.attachments(ctx, ids...)
	if err != nil {
		return err
	}
	for i := range ms {
		ms[i].Attachments = by[ms[i].ID]
	}
	return nil
}

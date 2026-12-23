package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The first-run token (migration 0737): install.sh prints one URL that carries it; the page behind the URL creates the owner account and spends it. Only its sha256 is stored.
var (
	ErrOwnerExists  = errors.New("an owner account already exists")
	ErrTokenInvalid = errors.New("this first-run link is not valid any more")
	ErrLoginInvalid = errors.New("The login may use letters, digits, dot, dash and underscore, up to 40 characters")
	ErrLoginTaken   = errors.New("That login is taken")
)

// FirstRunTTL is how long a printed token works.
const FirstRunTTL = 24 * time.Hour

var loginRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)

// FirstRun reads and spends first-run tokens.
type FirstRun struct{ DB *pgxpool.Pool }

func tokenSum(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}

// HasOwner reports whether an owner account exists, disabled or not: a disabled owner is still the owner, and a token must not make a second one.
func HasOwner(ctx context.Context, q DBTX) (bool, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM ao.users WHERE role='owner'`).Scan(&n)
	return n > 0, err
}

// ownerGone is nil while no owner exists, ErrOwnerExists once one does.
func ownerGone(ctx context.Context, q DBTX) error {
	has, err := HasOwner(ctx, q)
	if err == nil && has {
		err = ErrOwnerExists
	}
	return err
}

// Issue makes a token that works for ttl and returns it (the only time it exists in the clear). Earlier unspent tokens stop working. It refuses once an owner exists.
func (f FirstRun) Issue(ctx context.Context, ttl time.Duration) (string, error) {
	if err := ownerGone(ctx, f.DB); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	tx, err := f.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `UPDATE ao.first_run_tokens SET used_at=now() WHERE used_at IS NULL`); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO ao.first_run_tokens(token_sha256, expires_at) VALUES ($1, now()+$2::interval)`, tokenSum(token), ttl.String()); err != nil {
		return "", err
	}
	return token, tx.Commit(ctx)
}

// Check says whether token may still create the owner: nil, ErrOwnerExists, or ErrTokenInvalid (unknown, spent or expired).
func (f FirstRun) Check(ctx context.Context, token string) error {
	if err := ownerGone(ctx, f.DB); err != nil {
		return err
	}
	var ok bool
	err := f.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.first_run_tokens WHERE token_sha256=$1 AND used_at IS NULL AND expires_at > now())`, tokenSum(token)).Scan(&ok)
	if err == nil && !ok {
		err = ErrTokenInvalid
	}
	return err
}

// CreateOwner spends token and makes the owner login with the password hash, in one transaction: a second use, an expired token or an existing owner changes nothing.
func (f FirstRun) CreateOwner(ctx context.Context, token, login, hash string) (int64, error) {
	if !loginRe.MatchString(login) {
		return 0, ErrLoginInvalid
	}
	tx, err := f.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7370001)`); err != nil { // one first run at a time
		return 0, err
	}
	if err = ownerGone(ctx, tx); err != nil {
		return 0, err
	}
	var tid int64
	err = tx.QueryRow(ctx, `UPDATE ao.first_run_tokens SET used_at=now() WHERE token_sha256=$1 AND used_at IS NULL AND expires_at > now() RETURNING id`, tokenSum(token)).Scan(&tid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrTokenInvalid
	} else if err != nil {
		return 0, err
	}
	var taken bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.users WHERE login=$1)`, login).Scan(&taken); err != nil {
		return 0, err
	}
	if taken {
		return 0, ErrLoginTaken // the token stays unspent: the transaction rolls back
	}
	id, err := setPasswordTx(ctx, tx, login, "owner", hash)
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'auth','auth.owner_created',$2)`, id, "owner account "+login+" created on the first-run page"); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// SetPassword makes the user login with role and hash, or changes the password of the one that exists (the CLI's `ao admin set-password`), and ends that user's sessions.
func SetPassword(ctx context.Context, db *pgxpool.Pool, login, role, hash string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, err := setPasswordTx(ctx, tx, login, role, hash)
	if err != nil {
		return err
	}
	tx.Exec(ctx, `UPDATE ao.auth_sessions SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, id) // a new password ends every session of this user
	if _, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'auth','auth.password_set',$2)`, id, "password set for "+login); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// setPasswordTx makes the system actor, the user's actor and the user row (the password only changes on an existing user), and returns the user's id.
func setPasswordTx(ctx context.Context, tx pgx.Tx, login, role, hash string) (int64, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT (name) DO NOTHING`); err != nil {
		return 0, err
	}
	var reserved bool // an actor of this name that is not a user (the system actor, an agent): a password must not attach to it
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.actors a WHERE a.name=$1 AND NOT EXISTS (SELECT 1 FROM ao.users u WHERE u.id=a.id))`, login).Scan(&reserved); err != nil {
		return 0, err
	}
	if reserved {
		return 0, ErrLoginTaken
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) ON CONFLICT (name) DO UPDATE SET name=EXCLUDED.name RETURNING id`, login).Scan(&id); err != nil {
		return 0, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$4,$3)
		ON CONFLICT (id) DO UPDATE SET password_hash=EXCLUDED.password_hash, disabled_at=NULL`, id, login, hash, role)
	return id, err
}

// OwnerName is the login name a text for or about the owner uses, so that no sentence says I or you; "the owner" on a box that has none yet.
func OwnerName(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) string {
	name := "the owner"
	q.QueryRow(ctx, `SELECT login FROM ao.users WHERE role='owner' AND disabled_at IS NULL ORDER BY id LIMIT 1`).Scan(&name)
	return name
}

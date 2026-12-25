// Package ops is the owner's alerts (design 13.3, backlog I1.2): problems stated once, in words, in one list (the status page) and on the phone (ntfy, through the broker).
//
// A problem is a key. Raise opens it (a no-op while it is open), Resolve closes it, and the next Raise after that is a new episode, pushed again. The Watch runs the causes
// of this package on one interval and raises or resolves their keys by itself; other code (the deputy-owner's checks, branch B1) calls Raise and Resolve directly.
// The Notifier pushes every new open episode once, with retry and backoff. The ntfy token is the broker's: this package only asks it (Sender).
//
// For code that raises its own keys (the deputy-owner's checks, branch B1): resolve the key on every exit path of the check (passed, failed differently, given up, card gone), or
// the alert stays open until an owner resolves it by hand. A key is stable per problem (deputy.check:<card>), so raising it again while it is open changes nothing.
package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Alert is one episode of a problem.
type Alert struct {
	ID          int64
	Key         string
	Episode     int
	Cause       string // what kind of problem: engine, overdue, readiness, ci, deputy ... (shown with the text)
	Text        string // what is wrong, in words
	OpenedAt    time.Time
	ResolvedAt  *time.Time
	ResolvedBy  string // the owner who resolved it by hand, "" when it resolved by itself
	ResolveNote string
	AckedBy     string
	AckedAt     *time.Time
	PushedAt    *time.Time
	Attempts    int
	PushError   string // the broker's last refusal, in words ("" when none)
	GaveUp      bool   // the notifier stopped trying (a refusal that trying again will not change)
}

// Open says whether the problem still stands.
func (a Alert) Open() bool { return a.ResolvedAt == nil }

// Alerts is what other packages code against (the deputy-owner's checks raise through it).
type Alerts interface {
	Raise(ctx context.Context, project int64, key, text, cause string) error
	Resolve(ctx context.Context, key string) error
	List(ctx context.Context) ([]Alert, error)
	Ack(ctx context.Context, id int64, who string) error
}

// Store keeps the alerts in ao.alerts. It holds no state of its own: any number of them over one database agree.
type Store struct{ DB *pgxpool.Pool }

var _ Alerts = Store{}

// RecentResolved is how far back List shows resolved alerts, and ListMax how many rows it returns at most.
const (
	RecentResolved = 7 * 24 * time.Hour
	ListMax        = 50
)

// ErrNoAlert is the answer of Ack and ResolveByHand for an id that is not an alert (ResolveByHand: not an open one).
var ErrNoAlert = errors.New("no such alert")

// Raise opens the key's next episode with text, unless the key is open already (then nothing changes, not even the text: the problem was stated once).
// project is the project the problem belongs to (a card's: the card's project), 0 for the box: archiving or deleting the project closes its alerts, and none is opened for a
// project that is archived or gone.
func (s Store) Raise(ctx context.Context, project int64, key, text, cause string) error {
	return s.raise(ctx, project, key, text, cause, nil)
}

// RaiseAt is Raise for a box problem whose words and urgency change while it is open: the phone is told at pushAt at the earliest. On an open key the words follow, and so does the
// time of a push that has not been tried yet.
func (s Store) RaiseAt(ctx context.Context, key, text, cause string, pushAt time.Time) error {
	return s.raise(ctx, 0, key, text, cause, &pushAt)
}

func (s Store) raise(ctx context.Context, project int64, key, text, cause string, pushAt *time.Time) error {
	if key == "" || text == "" {
		return fmt.Errorf("ops.Raise: a key and a text are required")
	}
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		// ON CONFLICT DO NOTHING covers both unique rules: the open one (the key is open) and (key, episode) (two raises after a resolve computed the same next number).
		var id int64
		if project != 0 {
			// the lock holds an archive or delete off until this alert is committed (it then closes it), and makes a raise that comes during one wait and see the project archived
			err := tx.QueryRow(ctx, `SELECT id FROM ao.projects WHERE id=$1 AND archived_at IS NULL FOR SHARE`, project).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		err := tx.QueryRow(ctx, `INSERT INTO ao.alerts(key, episode, cause, text, project_id, next_try_at)
			SELECT $1, coalesce((SELECT max(episode) FROM ao.alerts WHERE key=$1),0)+1, $3, $2, nullif($4::bigint, 0), coalesce($5::timestamptz, now())
			ON CONFLICT DO NOTHING RETURNING id`, key, text, cause, project, pushAt).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			if pushAt != nil {
				_, err = tx.Exec(ctx, `UPDATE ao.alerts SET text=$2, next_try_at=CASE WHEN pushed_at IS NULL AND attempts=0 THEN $3 ELSE next_try_at END WHERE key=$1 AND resolved_at IS NULL`, key, text, *pushAt)
				return err
			}
			return nil
		}
		if err != nil {
			return err
		}
		return history(ctx, tx, "", "alert.raised", fmt.Sprintf("alert %s raised: %s", key, text))
	})
}

// Resolve closes the key's open episode, if there is one.
func (s Store) Resolve(ctx context.Context, key string) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ao.alerts SET resolved_at=now() WHERE key=$1 AND resolved_at IS NULL`, key)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return history(ctx, tx, "", "alert.resolved", "alert "+key+" resolved by itself")
	})
}

// List returns the open alerts (newest first), then the ones resolved in the last RecentResolved (newest first), ListMax at most.
func (s Store) List(ctx context.Context) ([]Alert, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, key, episode, cause, text, opened_at, resolved_at, coalesce(resolved_by,''), coalesce(resolve_note,''), coalesce(acked_by,''), acked_at, pushed_at, attempts,
		coalesce(push_error,''), next_try_at='infinity' FROM ao.alerts
		WHERE resolved_at IS NULL OR resolved_at > now() - $1::interval
		ORDER BY (resolved_at IS NULL) DESC, coalesce(resolved_at, opened_at) DESC, id DESC LIMIT $2`, RecentResolved.String(), ListMax)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Alert, error) {
		var a Alert
		err := r.Scan(&a.ID, &a.Key, &a.Episode, &a.Cause, &a.Text, &a.OpenedAt, &a.ResolvedAt, &a.ResolvedBy, &a.ResolveNote, &a.AckedBy, &a.AckedAt, &a.PushedAt, &a.Attempts, &a.PushError, &a.GaveUp)
		return a, err
	})
}

// ResolveByHand closes the open alert id for an owner (who, with why), logged in history. If the problem is still there, its cause raises the next episode at its next round.
func (s Store) ResolveByHand(ctx context.Context, id int64, who, why string) error {
	if who == "" || strings.TrimSpace(why) == "" {
		return fmt.Errorf("ops.ResolveByHand: who and why are required")
	}
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var key string
		err := tx.QueryRow(ctx, `UPDATE ao.alerts SET resolved_at=now(), resolved_by=$2, resolve_note=$3 WHERE id=$1 AND resolved_at IS NULL RETURNING key`, id, who, why).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAlert
		}
		if err != nil {
			return err
		}
		return history(ctx, tx, who, "alert.resolved", fmt.Sprintf("alert %s resolved by hand by %s: %s", key, who, why))
	})
}

// ResolveBy closes the open alert of a key for the actor who removed what it was about (its history row is theirs), with why. False, and nothing written, when the key has no open alert.
func (s Store) ResolveBy(ctx context.Context, key string, actor int64, why string) (bool, error) {
	var done bool
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var who string
		err := tx.QueryRow(ctx, `UPDATE ao.alerts SET resolved_at=now(), resolved_by=(SELECT name FROM ao.actors WHERE id=$2), resolve_note=$3 WHERE key=$1 AND resolved_at IS NULL RETURNING resolved_by`, key, actor, why).Scan(&who)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		done = true
		return history(ctx, tx, who, "alert.resolved", fmt.Sprintf("alert %s resolved by %s: %s", key, who, why))
	})
	return done, err
}

// SendAgain makes a given-up alert due at once (an owner's Send again on Health), logged in history. ErrNoAlert unless id is open, unacknowledged, undelivered and given up.
func (s Store) SendAgain(ctx context.Context, id int64, who string) error {
	if who == "" {
		return fmt.Errorf("ops.SendAgain: who is required")
	}
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var key string
		err := tx.QueryRow(ctx, `UPDATE ao.alerts SET next_try_at=now() WHERE id=$1 AND `+gaveUp+` RETURNING key`, id).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAlert
		}
		if err != nil {
			return err
		}
		return history(ctx, tx, who, "alert.sent_again", fmt.Sprintf("alert %s sent to the phone again by %s", key, who))
	})
}

// Ack records that who has seen the alert (its first ack counts; a second is a no-op). An acked alert stays in the list until it resolves; the notifier stops trying to push it.
func (s Store) Ack(ctx context.Context, id int64, who string) error {
	if who == "" {
		return fmt.Errorf("ops.Ack: who is required")
	}
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var key string
		var acked bool
		if err := tx.QueryRow(ctx, `SELECT key, acked_at IS NOT NULL FROM ao.alerts WHERE id=$1 FOR UPDATE`, id).Scan(&key, &acked); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoAlert
		} else if err != nil {
			return err
		}
		if acked {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.alerts SET acked_by=$2, acked_at=now() WHERE id=$1`, id, who); err != nil {
			return err
		}
		return history(ctx, tx, who, "alert.acked", fmt.Sprintf("alert %s acknowledged by %s", key, who))
	})
}

// history writes the infra row: by the actor named who (a user's login or an agent's name), or by the system.
func history(ctx context.Context, tx pgx.Tx, who, action, summary string) error {
	_, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, summary, link)
		VALUES (coalesce((SELECT id FROM ao.actors WHERE name=$1 AND $1<>''), (SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1)), 'infra', $2, $3, '/health')`, who, action, summary)
	return err
}

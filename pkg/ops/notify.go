package ops

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Sender pushes one message to the owner's phone. The product's is the broker's admin socket (broker.AdminClient.Notify): the broker resolves the ntfy server, the owner's topic
// and the token, so the app sees none of them. An error that has Permanent() true (the broker or ntfy refused the message itself) is given up; anything else (no answer, a 5xx,
// a rate limit, a timeout) is tried again with backoff.
type Sender interface {
	Notify(ctx context.Context, title, text string, priority int) error
}

// Notifier pushes each new open, unacknowledged episode once, retrying with backoff until it is delivered, resolved, acknowledged, or refused.
//
// A refused alert is given up under the push configuration it was refused with (push_config). It becomes due again when that configuration changes (the owner fixed the server,
// the topic or the token: Config reads the broker's signature of them) or when an owner says Send again (Store.SendAgain).
//
// The schedule is in the database (ao.alerts next_try_at), so the backoff survives a restart and any number of notifiers over one database push each episode once: a notifier
// claims due rows with UPDATE ... WHERE id IN (SELECT ... FOR UPDATE SKIP LOCKED), moving next_try_at past Lease, and only then sends. The one duplicate left: a crash after the
// broker took the message and before pushed_at is written; the lease ends and the next claim sends it again. That is accepted: twice on the phone beats never.
type Notifier struct {
	DB      *pgxpool.Pool
	Send    Sender
	Every   time.Duration // how often it looks; default 5 s
	Backoff time.Duration // the first retry's wait, doubled per attempt up to MaxBackoff; default 10 s
	Log     *log.Logger
	// Now is the time the schedule is read and written against (next_try_at). nil: the database's now(), one clock for every notifier over the database. A test sets it and moves it
	// instead of sleeping through a backoff.
	Now func() time.Time
	// Config is the broker's current push configuration, as a signature (broker.NotifyStatus.Config); nil: given-up alerts wait for Send again.
	Config func(ctx context.Context) (string, error)
	// NotSetUp says that the phone is not set up at all (the broker answers and holds no ntfy topic, server or token): nothing is tried, so no attempt and no failure is written on an
	// alert for a feature nobody turned on. nil, or a broker that does not answer, tries as before. Once the owner sets the phone up, the alerts still open are pushed.
	NotSetUp func(ctx context.Context) bool
}

// MaxBackoff caps the wait between tries. A notifier claims at most Batch rows at a time and gives each send at most SendTimeout, so the claim's Lease (how long the rows are
// its own before another notifier may try them) outlasts the whole batch.
const (
	MaxBackoff  = 10 * time.Minute
	Lease       = 2 * time.Minute
	Batch       = 3
	SendTimeout = 30 * time.Second
)

// Run looks every Every until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	every := n.Every
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := n.Once(ctx); err != nil && ctx.Err() == nil {
			n.logf("ops: notifier: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (n *Notifier) logf(f string, a ...any) {
	if n.Log != nil {
		n.Log.Printf(f, a...)
	} else {
		log.Printf(f, a...)
	}
}

type due struct {
	id       int64
	key      string
	cause    string
	text     string
	at       time.Time
	attempts int
}

// gaveUp selects the open, unacknowledged, undelivered alerts the notifier stopped trying.
const gaveUp = `resolved_at IS NULL AND acked_at IS NULL AND pushed_at IS NULL AND next_try_at='infinity'`

// config is the broker's push configuration now, "" when it cannot be read.
func (n *Notifier) config(ctx context.Context) string {
	if n.Config == nil {
		return ""
	}
	c, err := n.Config(ctx)
	if err != nil {
		return ""
	}
	return c
}

// rearm makes the given-up alerts due again whose push configuration has changed since they were refused. It asks the broker only while there are such alerts.
func (n *Notifier) rearm(ctx context.Context) error {
	var some bool
	if n.Config == nil || n.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.alerts WHERE `+gaveUp+`)`).Scan(&some) != nil || !some {
		return nil
	}
	c := n.config(ctx)
	if c == "" {
		return nil
	}
	_, err := n.DB.Exec(ctx, `UPDATE ao.alerts SET next_try_at=now() WHERE `+gaveUp+` AND push_config IS DISTINCT FROM $1`, c)
	return err
}

// Once makes given-up alerts due again where the configuration changed, then claims what is due now (Batch at most) and pushes it.
func (n *Notifier) Once(ctx context.Context) error {
	if err := n.rearm(ctx); err != nil {
		return err
	}
	if n.NotSetUp != nil && n.NotSetUp(ctx) {
		return nil
	}
	// A muted cause (Settings > Notifications, one phone switch per cause) is raised and listed but not claimed, so it costs no attempt; unmuted, its open alerts are pushed then.
	var rawMuted []byte
	if err := n.DB.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='notify_muted_causes'`).Scan(&rawMuted); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	muted := append([]string{}, MutedCauses(rawMuted)...)
	rows, err := n.DB.Query(ctx, `UPDATE ao.alerts SET attempts=attempts+1, next_try_at=coalesce($3::timestamptz, now())+make_interval(secs => $1)
		WHERE id IN (SELECT id FROM ao.alerts WHERE resolved_at IS NULL AND acked_at IS NULL AND pushed_at IS NULL AND next_try_at<=coalesce($3::timestamptz, now()) AND cause <> ALL($4::text[]) ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING id, key, cause, text, opened_at, attempts`, Lease.Seconds(), Batch, n.at(), muted)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.id, &d.key, &d.cause, &d.text, &d.at, &d.attempts)
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		// No link: the app has no base URL setting, and a relative one is no use on a phone.
		sctx, cancel := context.WithTimeout(ctx, SendTimeout)
		said := d.text
		if d.cause == ImageBuildName {
			said, _, _ = strings.Cut(said, "\n\n") // the build log stays in the app
		}
		serr := n.Send.Notify(sctx, "Factory alert: "+d.cause, said+"\nSince "+d.at.UTC().Format("Jan 2 15:04 MST")+".", 4)
		cancel()
		var perm interface{ Permanent() bool }
		switch {
		case serr == nil:
			_, err = n.DB.Exec(ctx, `UPDATE ao.alerts SET pushed_at=now(), push_error=NULL WHERE id=$1`, d.id)
		case errors.As(serr, &perm) && perm.Permanent():
			_, err = n.DB.Exec(ctx, `UPDATE ao.alerts SET next_try_at='infinity', push_error=$2, push_config=nullif($3::text,'') WHERE id=$1`, d.id, clip(serr.Error(), 400), n.config(ctx))
			n.logf("ops: alert %s not pushed, not tried again until the phone settings change or an owner sends it again: %v", d.key, serr)
		default:
			_, err = n.DB.Exec(ctx, `UPDATE ao.alerts SET next_try_at=coalesce($4::timestamptz, now())+make_interval(secs => $2), push_error=$3 WHERE id=$1`, d.id, n.backoff(d.attempts).Seconds(), clip(serr.Error(), 400), n.at())
			n.logf("ops: alert %s (try %d) not pushed: %v", d.key, d.attempts, serr)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// at is the time the schedule runs on: Now's, or nil for the database's own now().
func (n *Notifier) at() any {
	if n.Now == nil {
		return nil
	}
	return n.Now()
}

func (n *Notifier) backoff(attempts int) time.Duration {
	b := n.Backoff
	if b <= 0 {
		b = 10 * time.Second
	}
	for i := 1; i < attempts && b < MaxBackoff; i++ {
		b *= 2
	}
	return min(b, MaxBackoff)
}

// Test sends the owner a test message now (the Test button of Settings > Notifications).
func Test(ctx context.Context, s Sender) error {
	if s == nil {
		return fmt.Errorf("this instance has no broker, so nothing can be sent")
	}
	return s.Notify(ctx, "Factory: test", "This is a test notice from the factory app. Alerts will arrive like this.", 3)
}

package work

import (
	"context"
	"strings"
)

// cardEnv is the environment of the card's last run, or nil when the card never ran.
func (w *W) cardEnv(ctx context.Context, cardID int64) *envVM {
	var ev envVM
	if err := w.DB.QueryRow(ctx, `SELECT e.name, r.mode, ev.image_ref, ev.image_digest, r.container_name, h.name||' '||h.version FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.envs e ON e.id=ev.env_id JOIN ao.harness_versions h ON h.id=r.harness_version_id WHERE r.card_id=$1 ORDER BY r.id DESC LIMIT 1`, cardID).
		Scan(&ev.Name, &ev.Mode, &ev.Image, &ev.Digest, &ev.Container, &ev.Harness); err != nil {
		return nil
	}
	if i := strings.IndexByte(ev.Image, '@'); i >= 0 {
		ev.Image = ev.Image[:i]
	}
	if i := strings.LastIndexByte(ev.Image, '/'); i >= 0 {
		ev.Image = ev.Image[i+1:]
	}
	if len(ev.Image) > 40 {
		ev.Image = ev.Image[:40] + "…"
	}
	return &ev
}

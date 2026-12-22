package health

import (
	"context"
	"errors"
	"strings"
)

// withheld is what a page shows in place of text that could not be cleaned of the run's secrets.
const withheld = "[withheld: the run's secrets cannot be taken out of this text right now (the broker does not answer); reload in a moment]"

// clean takes the run's own secret values out of texts in one call to the broker (a NUL joins them; the product's records hold no NUL: Postgres text cannot), as the Runs screen does
// (web/screens/runs). It fails closed: an error means none of the texts may be shown. With no redactor (an instance without a broker) the texts are as stored; with no run there is
// nobody to ask, and nothing is shown.
func (h *H) clean(ctx context.Context, run int64, texts []string) ([]string, error) {
	if h.Redact == nil || len(texts) == 0 {
		return texts, nil
	}
	if run == 0 {
		return nil, errors.New("no run to ask the broker for")
	}
	var key string
	if err := h.DB.QueryRow(ctx, `SELECT run_key FROM ao.runs WHERE id=$1`, run).Scan(&key); err != nil {
		return nil, err
	}
	out, err := h.Redact.Redact(ctx, key, []byte(strings.Join(texts, "\x00")))
	if err != nil {
		return nil, err
	}
	back := strings.Split(string(out), "\x00")
	if len(back) != len(texts) {
		return nil, errors.New("the broker's answer does not match the texts asked")
	}
	return back, nil
}

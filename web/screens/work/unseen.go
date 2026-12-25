package work

import (
	"encoding/json"
	"fmt"
	"net/http"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/web/core"
)

// unseenVM is the card's send-back at Publish for commits no review or test saw, with the owner's way past it (PAR-174).
type unseenVM struct {
	Head, Short string
	Commits     []unseenCommit
	Asked, Can  bool // Asked: a question waits for the owner's answer first; Can: the viewer is the owner
}

type unseenCommit struct{ Short, Author, Subject string }

func (w *W) unseen(r *http.Request, u *core.User, cardID int64) *unseenVM {
	var out []byte
	var asked bool
	err := w.DB.QueryRow(r.Context(), `SELECT e.output, EXISTS (SELECT 1 FROM ao.decisions d WHERE d.card_id=c.id AND d.kind='engine' AND d.status='waiting')
		FROM ao.cards c JOIN LATERAL (SELECT status, output FROM ao.effects WHERE card_id=c.id AND kind='publish' AND starts_with(key, 'card:'||c.uid||':p'||c.placement_seq||':') ORDER BY started_at DESC LIMIT 1) e ON true
		WHERE c.id=$1 AND c.state NOT IN ('idle','done') AND e.status='failed' AND e.output ? 'unseen'`, cardID).Scan(&out, &asked)
	var rec engine.UnseenRecord
	if err != nil || json.Unmarshal(out, &rec) != nil || rec.Stale {
		return nil
	}
	v := &unseenVM{Head: rec.Head, Short: fmt.Sprintf("%.12s", rec.Head), Asked: asked, Can: u.CanDecide()}
	for _, cm := range rec.Commits {
		v.Commits = append(v.Commits, unseenCommit{Short: fmt.Sprintf("%.8s", cm.SHA), Author: cm.Author, Subject: cm.Subject})
	}
	return v
}

func (w *W) cardPublishUnreviewed(wr http.ResponseWriter, r *http.Request, u *core.User) {
	key := r.PathValue("key")
	id, _, ok := w.cardRef(r, key)
	if !ok {
		notFound(wr)
		return
	}
	r.ParseForm()
	_, err := w.apply(r, u, contract.Command{Kind: "publish_unreviewed", Card: id, Option: r.PostForm.Get("head"), Reason: r.PostForm.Get("reason")}, r.PostForm.Get("cmd"))
	w.afterAction(wr, r, u, key, err, "")
}

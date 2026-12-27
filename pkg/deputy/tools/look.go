package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/deputy"
)

// recordLookTool is what a run started for open alerts says it found (pkg/deputy/looks).
const recordLookTool = "record_look"

// lookWords caps each text of a finding.
const lookWords = 1000

func init() {
	Classes[recordLookTool] = "read" // classed read so that a read-only look may still say what it found; only a look run may call it
	defs[recordLookTool] = def{"Write your finding on one alert named in your message: what you found and what you did (say \"nothing\" and why when you did nothing), and the key of the card you filed if you filed one. Call it once for each alert. Only a run that was started to look at alerts may call it.",
		`{"type":"object","properties":{"id":{"type":"integer","minimum":1},"found":{"type":"string","maxLength":1000},"did":{"type":"string","maxLength":1000},"card":{"type":"string","maxLength":40}},"required":["id","found","did"]}`, (*Server).recordLook}
}

func kept(text string) string {
	text = strings.TrimSpace(string(RedactPatterns([]byte(text))))
	if len(text) > lookWords {
		text = cut.At(text, lookWords)
	}
	return text
}

// recordLook stores the finding on an alert of the look this run's chat is; an alert that closed during the turn still takes it. The run must have read no open web and nobody typed into it.
func (s *Server) recordLook(ctx context.Context, by deputy.Caller, raw json.RawMessage) (string, error) {
	var in struct {
		ID               int64 `json:"id"`
		Found, Did, Card string
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if !by.Look || by.OpenEgress || by.Asked {
		return "", fmt.Errorf("refused: only a run that was started to look at alerts, which nobody typed into and which read no open web, writes a finding")
	}
	found, did, card := kept(in.Found), kept(in.Did), strings.ToUpper(strings.TrimSpace(in.Card))
	if found == "" || did == "" {
		return "", fmt.Errorf("a finding needs what you found and what you did (say nothing and why when you did nothing)")
	}
	if card != "" {
		var there bool
		if err := s.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1)`, card).Scan(&there); err != nil {
			return "", err
		}
		if !there {
			return "", fmt.Errorf("there is no card %s; leave card out when you filed none", card)
		}
	}
	tag, err := s.DB.Exec(ctx, `WITH w AS (UPDATE ao.alert_look_items i SET found=$3, did=$4, card=$5, found_at=now() FROM ao.alert_looks l
			WHERE l.id=i.look_id AND l.chat_id=$1 AND l.state='going' AND i.alert_id=$2 RETURNING 1) SELECT pg_notify('ao','') FROM w`, by.ChatID, in.ID, found, did, card)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", fmt.Errorf("refused: %d is not an alert of this run's look", in.ID)
	}
	return fmt.Sprintf("Finding on alert %d written.", in.ID), nil
}

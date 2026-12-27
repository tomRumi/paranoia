package tools

// What a run woken for one project may do (deputy.Caller.Project): the calls listed here, on that project, and nothing else. The broker gives such a run no other server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/runs"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/memory/record"
)

// The tools of a woken run and of a proposal.
func init() {
	for name, d := range map[string]def{
		"project_papers": {"A run woken for a project: read what an answer may rest on, the project's goals, the instructions and its verified memory notes.",
			`{"type":"object","properties":{}}`, (*Server).projectPapers},
		"answer_question": {"A run woken for a project: answer the question a card's agent asked, for the owner. source is instructions, goals or note:<id> (project_papers), and quote is the words of that source that settle it, as written. A question marked never-alone is the owner's.",
			`{"type":"object","properties":{"card":{"type":"string","maxLength":40},"answer":{"type":"string","maxLength":4000},"source":{"type":"string","maxLength":60},"quote":{"type":"string","maxLength":1000}},"required":["card","answer","source","quote"]}`, (*Server).answerQuestion},
		"raise_decision": {"A run woken for a blocked card: put one Decision to the owner when you cannot repair it. tried says what you looked at and did.",
			`{"type":"object","properties":{"title":{"type":"string","maxLength":120},"tried":{"type":"string","maxLength":4000}},"required":["title","tried"]}`, (*Server).raiseDecision},
		"propose_start": {"From a turn the owner typed: propose to start a Backlog card. It puts \"Start X next?\" with a Start button in the thread and the Inbox; only the owner's press moves the card.",
			`{"type":"object","properties":{"card":{"type":"string","maxLength":40}},"required":["card"]}`, (*Server).proposeStart},
	} {
		defs[name] = d
	}
}

// wokenActions are the owner's actions such a run reaches through act; a class that is off is still refused by the gateway.
var wokenActions = map[string]bool{"moves_move": true, "moves_unblock": true, "moves_rerun": true, "projects_get_settings": true, "projects_save_settings": true, "cards_add_criteria": true}

// minQuote is the shortest quote that says something about a source.
const minQuote = 12

func outside(by deputy.Caller, what string) error {
	return fmt.Errorf("refused: this run was woken for the project %s only, and %s is not part of that. Leave it to the owner", by.Slug, what)
}

// woken holds a bound run to its project and returns the arguments the tool is run with. While the owner has paused the project, or the run stopped, it only reads and asks.
func (s *Server) woken(ctx context.Context, by deputy.Caller, name, args string) (string, error) {
	var in struct {
		Card, Project, Action string
		Input                 struct {
			Card, Project string
			Settings      struct {
				Goals             string
				Active            bool
				Connector, Config json.RawMessage
			}
		}
	}
	if err := decode(json.RawMessage(args), &in); err != nil {
		return "", err
	}
	write := Classes[name] == "write"
	switch name {
	case "project_papers", "list_actions", "raise_decision", "answer_question":
	case "list_cards":
		var list map[string]any
		if err := decode(json.RawMessage(args), &list); err != nil {
			return "", err
		}
		list = map[string]any{"project": by.Slug, "stage": list["stage"]}
		if list["stage"] == nil {
			delete(list, "stage")
		}
		b, err := json.Marshal(list)
		return string(b), err
	case "get_card", "get_change", "comment_on_card":
		if err := s.cardIn(ctx, by, in.Card); err != nil {
			return "", err
		}
	case "act":
		if !wokenActions[in.Action] {
			return "", outside(by, "the action "+in.Action)
		}
		if strings.HasPrefix(in.Action, "moves_") || in.Action == "cards_add_criteria" {
			if err := s.cardIn(ctx, by, in.Input.Card); err != nil {
				return "", err
			}
			break
		}
		if in.Input.Project != by.Slug {
			return "", outside(by, "the project "+in.Input.Project)
		}
		write = in.Action == "projects_save_settings"
		if write {
			var goals string
			var active bool
			if err := s.DB.QueryRow(ctx, `SELECT goals, active FROM ao.projects WHERE id=$1`, by.Project).Scan(&goals, &active); err != nil {
				return "", err
			}
			st := in.Input.Settings
			if st.Goals != goals || st.Active != active || st.Connector != nil || st.Config != nil {
				return "", fmt.Errorf("refused: the goals, whether the project is active and its connector are the owner's. Send Goals and Active as projects_get_settings shows them, and no Connector or Config")
			}
		}
	default:
		return "", outside(by, name)
	}
	if write && name != "raise_decision" {
		if s.Runs == nil {
			return "", fmt.Errorf("refused: this server cannot say whether the project is paused, so nothing is changed")
		}
		st, err := s.Runs.Read(ctx, by.Project)
		if err != nil {
			return "", err
		}
		prepares := name == "comment_on_card" || in.Action == "cards_add_criteria" // the preparation of a card only the owner starts
		if !st.Live || len(st.Order) == 0 || st.Paused || st.Stopped != "" || !prepares && !st.Running() {
			return "", fmt.Errorf("refused: the owner has paused the project %s or the run has stopped, so nothing is changed now", by.Slug)
		}
	}
	return args, nil
}

func (s *Server) cardIn(ctx context.Context, by deputy.Caller, key string) error {
	var in bool
	if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1 AND p.id=$2)`, key, by.Project).Scan(&in); err != nil {
		return err
	}
	if !in {
		return outside(by, "the card "+key)
	}
	return nil
}

func bound(by deputy.Caller) error {
	if by.Project == 0 {
		return fmt.Errorf("refused: this tool is for a run the deputy-owner was woken for, about one project")
	}
	return nil
}

type papers struct {
	Goals, Instructions, FactoryInstructions string
	Notes                                    []note
	NotesError                               string `json:",omitempty"`
}

type note struct{ ID, Text string }

// papersOf reads what an answer may rest on: the goals, the instructions and the notes the owner verified (pkg/memory/record). A note nobody verified is an agent's word, and one the
// deputy-owner verified is its own: no source. Nor is a wiki page.
func (s *Server) papersOf(ctx context.Context, by deputy.Caller) (p papers, err error) {
	const latest = `SELECT coalesce((SELECT body_md FROM ao.instruction_versions WHERE project_id IS NOT DISTINCT FROM $1 ORDER BY version DESC LIMIT 1),'')`
	if err = s.DB.QueryRow(ctx, `SELECT goals FROM ao.projects WHERE id=$1`, by.Project).Scan(&p.Goals); err != nil {
		return p, err
	}
	if err = s.DB.QueryRow(ctx, latest, by.Project).Scan(&p.Instructions); err != nil {
		return p, err
	}
	if err = s.DB.QueryRow(ctx, latest, nil).Scan(&p.FactoryInstructions); err != nil {
		return p, err
	}
	if s.Notes == nil {
		p.NotesError = "this instance has no memory to read"
		return p, nil
	}
	all, nerr := s.Notes(ctx, by.Slug)
	if nerr != nil {
		p.NotesError = nerr.Error()
		return p, nil
	}
	if err := record.Baseline(ctx, s.DB, by.Project, func(context.Context) ([]memory.Note, error) { return all, nil }); err != nil {
		return p, err
	}
	rows, err := record.Of(ctx, s.DB, by.Project)
	if err != nil {
		return p, err
	}
	for _, n := range all {
		key := record.Key(n)
		if n.Status != "unverified" && rows[key].Ground(true) {
			p.Notes = append(p.Notes, note{n.Short, n.Text})
		}
	}
	// a note the owner verified that the service has since merged into a page: its own text stays ground, until the owner stops it
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		if r := rows[key]; r.State == record.Merged && r.Ground(false) {
			p.Notes = append(p.Notes, note{key[:min(8, len(key))], r.Body})
		}
	}
	return p, nil
}

func (s *Server) projectPapers(ctx context.Context, by deputy.Caller, _ json.RawMessage) (string, error) {
	if err := bound(by); err != nil {
		return "", err
	}
	p, err := s.papersOf(ctx, by)
	if err != nil {
		return "", err
	}
	return asJSON(p)
}

// has says whether the source holds the quote, however its lines are broken.
func has(p papers, source, quote string) bool {
	texts := map[string][]string{"instructions": {p.Instructions, p.FactoryInstructions}, "goals": {p.Goals}}[source]
	if id, ok := strings.CutPrefix(source, "note:"); ok {
		for _, n := range p.Notes {
			if n.ID == id {
				texts = append(texts, n.Text)
			}
		}
	}
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for _, t := range texts {
		if strings.Contains(flat(t), flat(quote)) {
			return true
		}
	}
	return false
}

func (s *Server) answerQuestion(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	var in struct{ Card, Answer, Source, Quote string }
	if err := decode(args, &in); err != nil {
		return "", err
	}
	if err := bound(by); err != nil {
		return "", err
	}
	if err := s.cardIn(ctx, by, in.Card); err != nil {
		return "", err
	}
	p, err := s.papersOf(ctx, by)
	if err != nil {
		return "", err
	}
	quote := strings.TrimSpace(in.Quote)
	if utf8.RuneCountInString(quote) < minQuote || !has(p, in.Source, quote) {
		return "", fmt.Errorf("refused: an answer names a source that exists (instructions, goals, or note:<id> of a verified note) and quotes at least %d characters of it as written; %q does not hold that quote. Without one, leave the question to the owner", minQuote, in.Source)
	}
	if s.Answer == nil {
		return "", fmt.Errorf("this server cannot answer questions")
	}
	who, err := s.actor(ctx)
	if err != nil {
		return "", err
	}
	out, err := s.Answer(ctx, who, in.Card, in.Answer, fmt.Sprintf("%s, %q", in.Source, quote))
	if err != nil {
		return "", err
	}
	return in.Card + ": " + out, nil
}

func (s *Server) raiseDecision(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	var in struct{ Title, Tried string }
	if err := decode(args, &in); err != nil {
		return "", err
	}
	if err := bound(by); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Tried) == "" {
		return "", fmt.Errorf("say what you tried and why it did not repair the card")
	}
	var wake int64
	err := s.DB.QueryRow(ctx, `SELECT w.id FROM ao.deputy_wakes w JOIN ao.runs r ON r.chat_id=w.chat_id WHERE r.id=$1 AND w.kind='block'`, by.RunID).Scan(&wake)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("refused: a Decision is for a blocked card; a question you cannot answer stays with the owner as it is")
	} else if err != nil {
		return "", err
	}
	if _, err := runs.FileBlock(ctx, s.DB, wake, in.Title, in.Tried); err != nil {
		return "", err
	}
	return "The owner has the Decision. End your turn.", nil
}

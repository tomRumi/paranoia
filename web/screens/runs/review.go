package runs

import (
	"context"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/report"
	"agent_orchestrator/pkg/review"
	"agent_orchestrator/web/core"
)

// The report's two sections of the weekly review (pkg/review): what recurs in the send-backs of the last 28 days, and whether what was proposed helped. They do not follow the page's period.
func (r *R) reviewTables(ctx context.Context, at time.Time) (findings, improvements core.Table, err error) {
	rep, err := report.Load(ctx, r.DB, at.Add(-review.Window), at)
	if err != nil {
		return findings, improvements, err
	}
	all, err := review.Proposals(ctx, r.DB)
	if err != nil {
		return findings, improvements, err
	}
	done, err := review.Improvements(ctx, r.DB, all, at)
	if err != nil {
		return findings, improvements, err
	}
	findings = core.Table{Key: "report-findings", Empty: "No reason came back in the last 28 days.", Columns: columns("Reason", "Sent back by", "Step", "Cards", "Proposal")}
	found, _ := review.Findings(rep)
	for i, f := range found {
		var made []string
		for _, p := range review.For(f, all) {
			made = append(made, cardLink(p.Key))
		}
		proposal := "none yet"
		if len(made) > 0 {
			proposal = strings.Join(made, ", ")
		}
		var cards []string
		for _, k := range f.Cards {
			cards = append(cards, cardLink(k))
		}
		by := template.HTMLEscapeString(f.Who)
		if f.Times > 1 {
			by += line(strconv.Itoa(f.Times) + " times")
		}
		findings.Rows = append(findings.Rows, core.Row{ID: strconv.Itoa(i), Cells: []core.Cell{core.Text(f.Reason), htmlCell(by, int64(f.Times)),
			core.Text(f.Project + ": " + f.Step), htmlCell(strings.Join(cards, ", "), int64(len(f.Cards))), htmlCell(proposal, int64(len(made)))}})
	}
	improvements = core.Table{Key: "report-improvements", RowKey: "card", Empty: "No finished proposal names a figure yet.", Columns: columns("Card", "Figure", "Before", "After", "Counted from")}
	for _, x := range done {
		improvements.Rows = append(improvements.Rows, core.Row{ID: x.Key, Cells: []core.Cell{
			htmlCell(cardLink(x.Key)+note(template.HTMLEscapeString(x.Title)), x.ID),
			core.Text(review.FigureWords(x.Figure) + ", " + x.At.String()),
			core.Text(x.Before.Words(x.Figure)),
			core.Text(x.After.Words(x.Figure)),
			htmlCell(whole(template.HTMLEscapeString(x.DoneAt.UTC().Format("2 Jan 2006")))+line(fmt.Sprintf("%d of 28 days", x.Days)), x.DoneAt.Unix())}})
	}
	return findings, improvements, nil
}

func cardLink(key string) string {
	e := template.HTMLEscapeString(key)
	return `<a class="text-nowrap" href="/card/` + e + `">` + e + `</a>`
}

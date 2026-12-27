package runs

// The report on the Runs page: where the time and the tokens of 7, 30 or 90 days went. One handler draws the report and every list behind a figure, from the same items
// (pkg/report), so a list holds what its figure counts.

import (
	"cmp"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/report"
	"agent_orchestrator/web/core"
)

// pick is what one figure counts: a step (of a workflow) or an agent, and which of their items. It is the link's query.
type pick struct {
	days  int
	at    time.Time // the end of the report's period: a list is cut as the report it was opened from
	show  string    // runs, cards, sendbacks, time
	what  string    // of runs: failed, repeated, known, worked. of send-backs: ci, unknown. of time: worked, answer, rest, unknown
	step  *report.Step
	agent int64
}

func (p pick) href() string {
	v := url.Values{"days": {strconv.Itoa(p.days)}, "at": {strconv.FormatInt(p.at.UnixMicro(), 10)}}
	if p.show != "" {
		v.Set("show", p.show)
	}
	if p.what != "" {
		v.Set("what", p.what)
	}
	if p.step != nil {
		v.Set("wf", strconv.FormatInt(p.step.Workflow, 10))
		v.Set("step", p.step.Name)
	}
	if p.agent != 0 {
		v.Set("agent", strconv.FormatInt(p.agent, 10))
	}
	return "/runs/report?" + v.Encode()
}

func (p pick) as(show, what string) pick { p.show, p.what = show, what; return p }

func readPick(v url.Values, now time.Time) pick {
	p := pick{days: 7, at: now, show: v.Get("show"), what: v.Get("what")}
	if n, _ := strconv.Atoi(v.Get("days")); n == 30 || n == 90 {
		p.days = n
	}
	if n, err := strconv.ParseInt(v.Get("at"), 10, 64); err == nil && n > 0 && n <= now.UnixMicro() {
		p.at = time.UnixMicro(n)
	}
	if v.Has("wf") {
		wf, _ := strconv.ParseInt(v.Get("wf"), 10, 64)
		p.step = &report.Step{Workflow: wf, Name: v.Get("step")}
	}
	p.agent, _ = strconv.ParseInt(v.Get("agent"), 10, 64)
	return p
}

func (p pick) has(s report.Step, card int64) bool {
	return p.step == nil || (card != 0 && s == *p.step)
}

// runs are the runs a figure counts. Time worked takes every run that was working in the period, the other figures the runs created in it.
func (p pick) runs(r *report.Report) []report.Run {
	var out []report.Run
	for _, x := range r.Runs {
		in := x.InPeriod
		if p.what == "worked" {
			in = !x.From.IsZero()
		}
		if in && p.has(x.Step, x.Card) && (p.agent == 0 || x.Agent == p.agent) && (p.what != "failed" || x.Failed) && (p.what != "repeated" || x.Repeated) && (p.what != "known" || x.Known) {
			out = append(out, x)
		}
	}
	return out
}

func (p pick) sendBacks(r *report.Report) []report.SendBack {
	var out []report.SendBack
	for _, x := range r.SendBacks {
		if p.has(x.Step, x.Card) && (p.what == "" || x.Kind == p.what) {
			out = append(out, x)
		}
	}
	return out
}

func (p pick) slices(r *report.Report) []report.Slice {
	var out []report.Slice
	for _, x := range r.Slices {
		if x.What == p.what && (p.step == nil || x.Step.Workflow == p.step.Workflow && (p.what == report.NoStep || x.Step == *p.step)) {
			out = append(out, x)
		}
	}
	return out
}

func sliceTime(s []report.Slice) (d time.Duration) {
	for _, x := range s {
		d += x.Length()
	}
	return d
}

func workedTime(runs []report.Run) (d time.Duration) {
	for _, x := range runs {
		d += x.Worked()
	}
	return d
}

func cardsOf(runs []report.Run) map[string]int {
	m := map[string]int{}
	for _, x := range runs {
		if x.Card != 0 {
			m[x.CardKey]++
		}
	}
	return m
}

type tokens struct{ in, cached, out, calls int64 }

func tokensOf(runs []report.Run) (t tokens, known int) {
	for _, x := range runs {
		if x.Known {
			known++
			t.in, t.cached, t.out, t.calls = t.in+x.In, t.cached+x.Cached, t.out+x.Out, t.calls+x.Calls
		}
	}
	return t, known
}

// length says a duration in its two largest units.
func length(d time.Duration) string {
	s := int64(d.Round(time.Second) / time.Second)
	switch {
	case s >= 86400:
		return fmt.Sprintf("%dd %dh", s/86400, s%86400/3600)
	case s >= 3600:
		return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
	case s >= 60:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

// count writes a number with its thousands apart.
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func many(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return count(int64(n)) + " " + word + "s"
}

func fig(p pick, text string) string {
	return `<a href="` + template.HTMLEscapeString(p.href()) + `">` + template.HTMLEscapeString(text) + `</a>`
}

func note(text string) string { return `<div class="small text-body-secondary">` + text + `</div>` }

// line is a small second line of a cell, kept unbroken.
func line(text string) string {
	return `<div class="small text-body-secondary text-nowrap">` + text + `</div>`
}

func whole(text string) string { return `<div class="text-nowrap">` + text + `</div>` }

func htmlCell(s string, sort int64) core.Cell {
	return core.Cell{HTML: template.HTML(s), Sort: strconv.FormatInt(sort, 10)}
}

// tokenCells are the two cells Tokens and Model calls of one row: unknown where no run reported, and how many did where not all.
func tokenCells(p pick, runs []report.Run) []core.Cell {
	t, known := tokensOf(runs)
	if known == 0 {
		u := htmlCell(fig(p.as("runs", ""), "unknown"), -1)
		return []core.Cell{u, u}
	}
	q := p.as("runs", "known")
	in := whole(fig(q, count(t.in)+" in")) + line(fig(q, count(t.cached)+" cached")) + whole(fig(q, count(t.out)+" out"))
	if known < len(runs) {
		in += line("known for " + count(int64(known)) + " of " + many(len(runs), "run"))
	}
	return []core.Cell{htmlCell(in, t.in+t.out), htmlCell(fig(q, count(t.calls)), t.calls)}
}

func columns(labels ...string) []core.Column {
	var out []core.Column
	for _, l := range labels {
		out = append(out, core.Column{Key: strings.ReplaceAll(strings.ToLower(l), " ", "-"), Label: l, Sortable: true})
	}
	return out
}

// stepRow is one line of the By step table.
func stepRow(r *report.Report, p pick, name string) core.Row {
	runs := p.as("runs", "").runs(r)
	cards := cardsOf(runs)
	var agents []string
	for _, x := range runs {
		if !slices.Contains(agents, x.AgentName) {
			agents = append(agents, x.AgentName)
		}
	}
	slices.Sort(agents)
	title := `<span class="text-nowrap">` + template.HTMLEscapeString(cmp.Or(name, "step unknown")) + `</span>`
	if len(agents) > 0 {
		title += note(template.HTMLEscapeString(strings.Join(agents, ", ")))
	}
	cardCell := fig(p.as("cards", ""), count(int64(len(cards))))
	if len(cards) > 0 {
		n := 0
		for _, v := range cards {
			n += v
		}
		cardCell += line(fig(p.as("runs", ""), fmt.Sprintf("%.1f runs each", float64(n)/float64(len(cards)))))
	}
	failed, repeated := p.as("runs", "failed").runs(r), p.as("runs", "repeated").runs(r)
	back, ci, unknown := p.as("sendbacks", "").sendBacks(r), p.as("sendbacks", report.KindCI).sendBacks(r), p.as("sendbacks", report.KindUnknown).sendBacks(r)
	backCell := fig(p.as("sendbacks", ""), count(int64(len(back))))
	if len(ci) > 0 {
		backCell += line(fig(p.as("sendbacks", report.KindCI), count(int64(len(ci)))+" red CI"))
	}
	if len(unknown) > 0 {
		backCell += line(fig(p.as("sendbacks", report.KindUnknown), count(int64(len(unknown)))+" CI or conflict"))
	}
	cells := []core.Cell{{HTML: template.HTML(title), Sort: name},
		htmlCell(fig(p.as("runs", ""), count(int64(len(runs)))), int64(len(runs))),
		htmlCell(cardCell, int64(len(cards))),
		htmlCell(fig(p.as("runs", "failed"), count(int64(len(failed)))), int64(len(failed))),
		htmlCell(fig(p.as("runs", "repeated"), count(int64(len(repeated)))), int64(len(repeated))),
		htmlCell(backCell, int64(len(back)))}
	// the history names the step for some cards: the waits are theirs
	named, at := map[int64]bool{}, map[int64]bool{}
	for _, x := range r.Slices {
		if x.Step == *p.step {
			at[x.Card] = true
			if x.What != report.Worked {
				named[x.Card] = true
			}
		}
	}
	worked := p.as("time", report.Worked)
	d := sliceTime(worked.slices(r))
	cells = append(cells, htmlCell(fig(worked, length(d)), int64(d)))
	for _, what := range []string{report.Answer, report.Rest} {
		q := p.as("time", what)
		if name == "" || len(named) == 0 && len(at) > 0 {
			cells = append(cells, htmlCell("unknown", -1))
			continue
		}
		d := sliceTime(q.slices(r))
		s := fig(q, length(d))
		if len(named) < len(at) {
			s += note("known for " + count(int64(len(named))) + " of " + many(len(at), "card"))
		}
		cells = append(cells, htmlCell(s, int64(d)))
	}
	return core.Row{ID: name, Cells: append(cells, tokenCells(p, runs)...)}
}

func agentRow(r *report.Report, p pick, name string) core.Row {
	runs := p.as("runs", "").runs(r)
	failed, repeated := p.as("runs", "failed").runs(r), p.as("runs", "repeated").runs(r)
	worked := p.as("runs", "worked")
	d := workedTime(worked.runs(r))
	n := len(cardsOf(runs))
	return core.Row{ID: strconv.FormatInt(p.agent, 10), Cells: append([]core.Cell{core.Text(name),
		htmlCell(fig(p.as("cards", ""), count(int64(n))), int64(n)),
		htmlCell(fig(p.as("runs", ""), count(int64(len(runs)))), int64(len(runs))),
		htmlCell(fig(p.as("runs", "failed"), count(int64(len(failed)))), int64(len(failed))),
		htmlCell(fig(p.as("runs", "repeated"), count(int64(len(repeated)))), int64(len(repeated))),
		htmlCell(fig(worked, length(d)), int64(d))}, tokenCells(p, runs)...)}
}

func (r *R) report(w http.ResponseWriter, q *http.Request, u *core.User) {
	p := readPick(q.URL.Query(), time.Now())
	from := p.at.Add(-time.Duration(p.days) * 24 * time.Hour)
	rep, err := report.Load(q.Context(), r.DB, from, p.at)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	span := core.Stamp(from, false) + " to " + core.Stamp(p.at, false)
	if p.show != "" {
		r.reportList(w, q, u, rep, p, span)
		return
	}
	type workflow struct {
		Name, NoStep, NoStepHref string
		Table                    core.Table
	}
	var flows []workflow
	for _, wf := range rep.Workflows {
		t := core.Table{Key: "report-steps", RowKey: "step", Empty: "Nothing in this period.", Columns: columns("Step", "Runs", "Cards", "Failed", "Repeated",
			"Send-backs", "Time worked", "Waited for answer", "Waited for the rest", "Tokens", "Model calls")}
		for _, name := range wf.Steps {
			at := p
			at.step = &report.Step{Workflow: wf.ID, Name: name}
			t.Rows = append(t.Rows, stepRow(rep, at, name))
		}
		f := workflow{Name: wf.Name, Table: t}
		at := p.as("time", report.NoStep)
		at.step = &report.Step{Workflow: wf.ID}
		cards := map[int64]bool{}
		for _, x := range at.slices(rep) {
			cards[x.Card] = true
		}
		if len(cards) > 0 {
			f.NoStep, f.NoStepHref = many(len(cards), "card"), at.href()
		}
		flows = append(flows, f)
	}
	names := map[int64]string{}
	for _, x := range rep.Runs {
		names[x.Agent] = x.AgentName
	}
	ids := make([]int64, 0, len(names))
	for id := range names {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int { return cmp.Compare(names[a], names[b]) })
	agents := core.Table{Key: "report-agents", RowKey: "agent", Empty: "No agent ran in this period.", Columns: columns("Agent", "Cards", "Runs", "Failed", "Repeated", "Time worked", "Tokens", "Model calls")}
	for _, id := range ids {
		at := p
		at.agent = id
		agents.Rows = append(agents.Rows, agentRow(rep, at, names[id]))
	}
	type period struct {
		Days int
		On   bool
		Href string
	}
	var periods []period
	for _, d := range []int{7, 30, 90} {
		periods = append(periods, period{d, d == p.days, "/runs/report?days=" + strconv.Itoa(d)})
	}
	findings, improvements, err := r.reviewTables(q.Context(), p.at)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	body := r.render("report_page", map[string]any{"Periods": periods, "Span": span, "Workflows": flows, "Agents": agents, "Findings": findings, "Improvements": improvements})
	r.Core.Render(w, q, u, 200, core.Page{Title: "Report", Crumbs: []core.Crumb{{Label: "Runs", Href: "/runs"}, {Label: "Report"}}, Body: body})
}

var kindWords = map[string]string{report.KindGate: "gate", report.KindEvidence: "evidence missing", report.KindCondition: "condition", report.KindCI: "red CI",
	report.KindConflict: "conflict with main", report.KindUnseen: "commits nobody saw", report.KindUnknown: "red CI or conflict"}

var runWords = map[string]string{"": "Runs", "failed": "Failed runs", "repeated": "Repeated runs", "known": "Runs with known tokens and model calls", "worked": "Time worked"}

var timeWords = map[string]string{report.Worked: "Time worked", report.Answer: "Waited for an answer", report.Rest: "Waited for the rest", report.NoStep: "Time at a step the history does not name"}

func cardCell(key string) core.Cell {
	e := template.HTMLEscapeString(key)
	return core.Cell{HTML: template.HTML(`<a href="/card/` + e + `">` + e + `</a>`), Sort: key}
}

func (r *R) whenCell(t time.Time) core.Cell {
	c := core.Text(unbroken(r.clock(t)))
	c.Sort = strconv.FormatInt(t.Unix(), 10)
	return c
}

func timeCell(d time.Duration) core.Cell {
	return htmlCell(template.HTMLEscapeString(length(d)), int64(d))
}

func numberCell(known bool, n int64) core.Cell {
	if !known {
		return htmlCell("unknown", -1)
	}
	return htmlCell(count(n), n)
}

func stepName(s report.Step) core.Cell { return core.Text(cmp.Or(s.Name, "step unknown")) }

// The lists behind the figures: each gives its heading, its rows and the total they add up to.
func cardList(rep *report.Report, p pick) (string, core.Table, string) {
	heading := "Cards"
	table := core.Table{Key: "report-cards", Empty: "No card.", Columns: columns("Card", "Runs")}
	runs := p.runs(rep)
	cards := cardsOf(runs)
	for key, n := range cards {
		table.Rows = append(table.Rows, core.Row{ID: key, Cells: []core.Cell{cardCell(key), htmlCell(count(int64(n)), int64(n))}})
	}
	slices.SortFunc(table.Rows, func(a, b core.Row) int { return cmp.Compare(a.ID, b.ID) })
	return heading, table, many(len(cards), "card")
}

func (r *R) sendBackList(rep *report.Report, p pick) (string, core.Table, string) {
	heading := "Send-backs"
	if p.what != "" {
		heading += ": " + kindWords[p.what]
	}
	list := p.sendBacks(rep)
	table := core.Table{Key: "report-sendbacks", Empty: "No send-back.", Columns: columns("When", "Card", "Step", "Kind", "Reason")}
	table.Columns[4].Class = "brk"
	for _, x := range list {
		table.Rows = append(table.Rows, core.Row{Cells: []core.Cell{r.whenCell(x.At), cardCell(x.CardKey), stepName(x.Step), core.Text(kindWords[x.Kind]), core.Text(x.Reason)}})
	}
	return heading, table, many(len(list), "send-back")
}

func (r *R) timeList(rep *report.Report, p pick) (string, core.Table, string) {
	heading := timeWords[p.what]
	list := p.slices(rep)
	table := core.Table{Key: "report-time", Empty: "No time.", Columns: columns("Card", "Step", "From", "To", "Length")}
	for _, x := range list {
		table.Rows = append(table.Rows, core.Row{Cells: []core.Cell{cardCell(x.CardKey), stepName(x.Step), r.whenCell(x.From), r.whenCell(x.To), timeCell(x.Length())}})
	}
	total := length(sliceTime(list)) + " in " + count(int64(len(list))) + " stretches"
	if len(list) == 1 {
		total = length(sliceTime(list)) + " in 1 stretch"
	}
	if p.what == report.NoStep {
		keys := map[int64]bool{}
		for _, x := range list {
			keys[x.Card] = true
		}
		total += " of " + many(len(keys), "card")
	}
	return heading, table, total
}

func (r *R) runList(rep *report.Report, p pick) (string, core.Table, string) {
	heading := runWords[p.what]
	list := p.runs(rep)
	var rows []listRow
	for _, x := range list {
		l := listRow{ID: x.ID, Agent: x.AgentName, Card: x.CardKey, Node: x.Step.Name, Status: x.Status, Model: x.Model, Reason: x.Reason, At: x.Created, Harness: x.Harness}
		if x.Card == 0 {
			l.Node = x.Kind
		}
		l.Icon, l.Started = icon(l.Status), r.clock(l.At)
		rows = append(rows, l)
	}
	table := r.runsTable(rows)
	table.Empty = "No run."
	table.Columns[7].Label = "Created"
	more := columns("Tokens in", "Cached", "Tokens out", "Model calls")
	if p.what == "worked" {
		more = columns("Time in period")
	}
	reason := table.Columns[len(table.Columns)-1]
	table.Columns = append(append(table.Columns[:len(table.Columns)-1], more...), reason)
	for i, x := range list {
		cells := []core.Cell{numberCell(x.Known, x.In), numberCell(x.Known, x.Cached), numberCell(x.Known, x.Out), numberCell(x.Known, x.Calls)}
		if p.what == "worked" {
			cells = []core.Cell{timeCell(x.Worked())}
		}
		c := table.Rows[i].Cells
		last := c[len(c)-1]
		table.Rows[i].Cells = append(append(c[:len(c)-1], cells...), last)
	}
	slices.Reverse(table.Rows)
	t, known := tokensOf(list)
	var total string
	switch {
	case p.what == "worked":
		total = length(workedTime(list)) + " in " + many(len(list), "run")
	case known == 0:
		total = many(len(list), "run") + "; tokens and model calls unknown"
	default:
		total = fmt.Sprintf("%s; %s tokens in (%s cached), %s out, %s model calls, known for %s of them", many(len(list), "run"), count(t.in), count(t.cached), count(t.out), count(t.calls), count(int64(known)))
	}
	return heading, table, total
}

// narrowedTo says which agent and which step the list is of.
func narrowedTo(rep *report.Report, p pick) (s string) {
	if p.agent != 0 {
		for _, x := range rep.Runs {
			if x.Agent == p.agent {
				s += " · " + x.AgentName
				break
			}
		}
	}
	if p.step == nil {
		return s
	}
	if p.what != report.NoStep {
		s += " · " + cmp.Or(p.step.Name, "step unknown")
	}
	for _, wf := range rep.Workflows {
		if wf.ID == p.step.Workflow {
			s += " · " + wf.Name
		}
	}
	return s
}

func (r *R) reportList(w http.ResponseWriter, q *http.Request, u *core.User, rep *report.Report, p pick, span string) {
	var heading, total string
	var table core.Table
	switch p.show {
	case "cards":
		heading, table, total = cardList(rep, p)
	case "sendbacks":
		heading, table, total = r.sendBackList(rep, p)
	case "time":
		heading, table, total = r.timeList(rep, p)
	default:
		p.show = "runs"
		heading, table, total = r.runList(rep, p)
	}
	heading += narrowedTo(rep, p)
	back := pick{days: p.days, at: p.at}
	body := r.render("report_list", map[string]any{"Back": back.href(), "Span": span, "Heading": heading, "Total": total, "Table": table})
	r.Core.Render(w, q, u, 200, core.Page{Title: heading, Crumbs: []core.Crumb{{Label: "Runs", Href: "/runs"}, {Label: "Report", Href: back.href()}, {Label: heading}}, Body: body})
}

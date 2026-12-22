package integrations

import (
	domain "agent_orchestrator/pkg/domain/integrations"
)

// checkVM is a Check as every integration page shows it (the "check_*" templates): green with its sentence, or red with the plain sentence, the pages that fix it and the raw
// text behind a "Details" disclosure. The words come from pkg/domain/integrations ownerwords.go (Check.Owner); no page words a failed Check itself.
type checkVM struct {
	ID, What    string // the id of the bar that shows it, and what ran when it is not a "Check" (a "Fetch")
	Checked, OK bool
	At, Text    string
	Detail      string
	Fixes       []domain.Link
	SaidAbove   bool // the banner above already says it (a failed press's outcome): the row only points to it
}

func checkOf(kind domain.Kind, name string, c domain.Check) checkVM {
	if c.At.IsZero() {
		return checkVM{}
	}
	o := c.Owner(kind, name)
	return checkVM{Checked: true, OK: o.OK, At: c.At.UTC().Format("2006-01-02 15:04") + " UTC", Text: o.Text, Detail: o.Detail, Fixes: o.Fixes}
}

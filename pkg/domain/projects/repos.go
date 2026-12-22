package projects

import (
	"context"

	"agent_orchestrator/pkg/domain/integrations"
)

// UnitOfWork is the integrations one for this domain's repositories: Do runs fn in one transaction (never nested: integrations.BeginUnit), Read is the repositories outside any
// transaction, whose writes fail with integrations.ErrReadOnly.
type UnitOfWork interface {
	Do(ctx context.Context, fn func(ctx context.Context, r Repos) error) error
	Read() Repos
}

// Repos are the repositories of one unit of work.
type Repos interface {
	History() integrations.HistoryRepo
	Projects() ProjectRepo
	Binding() BindRepo
}

// Connectors is the broker's side of a save: which connectors are installed, and what the project's own connector offers. Both are asked BEFORE any row lock is taken: the call
// goes to the broker and may take its time.
type Connectors interface {
	// Installed lists the installed connectors (model provider modules included: they carry Provider). ErrNoBroker when this instance has none.
	Installed(ctx context.Context) ([]integrations.InstalledConnector, error)
	// Offer is what the connector the project stores offers, with its own config applied; the zero Offer for a project that names none. A connector that is not installed or did
	// not answer is Err, in words.
	Offer(ctx context.Context, slug string) Offer
}

// ProjectRepo is ao.projects. It records no history: the service does, in the same unit.
type ProjectRepo interface {
	SecretRepo
	// Get is the unarchived project of that slug; with lock it holds the row until the unit ends. An empty or unknown slug is a 404 refusal.
	Get(ctx context.Context, slug string, lock bool) (Project, error)
	// Save writes the project's goals, limits, evidence, connector and its config, in the name of by (the goals trigger writes the new goals version as them). p.Active can only
	// STOP a running project: the project stays as it is when p.Active is true (SwitchOn turns it on).
	Save(ctx context.Context, p Project, by int64) error
	// SwitchOn turns the project on and writes its history row ("switched <slug> on from <from>") in the unit; it reports whether the project changed.
	SwitchOn(ctx context.Context, p Project, by int64, from string) (bool, error)
	// GoalsVersions are the saved versions of the project's goals, newest first.
	GoalsVersions(ctx context.Context, id int64, n int) ([]VersionRow, error)
}

// BindRepo is the rule of a project that runs its workflow, read from its rows (pkg/wfbind).
type BindRepo interface {
	// Gaps is what the project lacks before it can run the workflow it is bound to, with the connector's answer (offer); empty: it can.
	Gaps(ctx context.Context, slug string, offer Offer) ([]Gap, error)
}

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// SkillSourceToken is the answer of POST /skillsource/<name>/git: the token of the source's credential, for ONE fetch of its mirror by the app (ops/skills/skills.sh mirror);
// empty when the source names no credential (a public repository).
type SkillSourceToken struct {
	Token string `json:"token,omitempty"`
}

// skillSourceGit is POST /skillsource/<name>/git (design M3 §6.2): a git skill source's credential read from the vault for one fetch, the same one-call hand-out as POST
// /git/<project>. The credential must be what the Skill sources picker offers (pkg/domain/integrations Offered for UseSkillSource: a tool credential shared by every project,
// never a managed one, never a project's), checked here again, since the row could have been written by hand. The hand-out is recorded (the name, never the value).
func (a *Admin) skillSourceGit(w http.ResponseWriter, r *http.Request) {
	tok, status, err := a.skillSourceToken(r.Context(), r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, SkillSourceToken{Token: tok})
}

func (a *Admin) skillSourceToken(ctx context.Context, name string) (string, int, error) {
	var credID *int64
	err := a.B.Pool.QueryRow(ctx, `SELECT credential_id FROM ao.skill_sources WHERE name=$1 AND kind='git' AND removed_at IS NULL`, name).Scan(&credID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", http.StatusNotFound, fmt.Errorf("there is no git skill source %q", name)
	} else if err != nil {
		return "", http.StatusServiceUnavailable, fmt.Errorf("the database did not answer: %v", shorten(err))
	}
	if credID == nil {
		return "", 0, nil
	}
	var c integrations.Credential
	var path, kind string
	if err := a.B.Pool.QueryRow(ctx, `SELECT name, bao_path, bao_field, connector_only, kind FROM ao.secret_refs WHERE id=$1`, *credID).Scan(&c.Name, &path, &c.Vault.Field, &c.ConnectorOnly, &kind); err != nil {
		return "", http.StatusConflict, fmt.Errorf("the credential of skill source %s cannot be read: %v", name, shorten(err))
	}
	c.Class = integrations.CredentialClass(kind)
	if c.Vault.Mount, c.Vault.Path, err = splitPath(path); err != nil {
		return "", http.StatusConflict, err
	}
	if err := integrations.Offered(c, integrations.For{Use: integrations.UseSkillSource}); err != nil {
		return "", http.StatusForbidden, fmt.Errorf("skill source %s cannot have its credential: %v", name, err)
	}
	if a.B.Vault == nil {
		return "", http.StatusServiceUnavailable, errors.New("the broker has no vault")
	}
	v, err := a.B.Vault.Read(ctx, c.Vault.Mount, c.Vault.Path, c.Vault.Field)
	if err != nil {
		return "", http.StatusBadGateway, fmt.Errorf("the credential %s cannot be read: %v", c.Name, shorten(err))
	}
	actor, err := a.B.systemActor(ctx)
	if err != nil {
		return "", http.StatusInternalServerError, err
	}
	to := "the fetch of skill source " + name
	a.B.Pool.Exec(ctx, `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, c.Name, to)
	if err := a.B.recordHandout(ctx, actor, 0, "secret "+c.Name+" handed to "+to); err != nil {
		return "", http.StatusInternalServerError, err
	}
	return v, 0, nil
}

// SkillSourceToken asks the broker for the token of a skill source's credential, for one fetch (POST /skillsource/<name>/git). "" with no error: the source names none.
func (c AdminClient) SkillSourceToken(ctx context.Context, name string) (string, error) {
	b, err := c.post(ctx, "/skillsource/"+name+"/git", nil)
	if err != nil {
		return "", err
	}
	var out SkillSourceToken
	return out.Token, json.Unmarshal(b, &out)
}

// SkillSourceBroker is the broker as the Skill sources service needs it (pkg/service/integrations SkillSourceBroker); its refusals are in fixed words that never carry a value.
type SkillSourceBroker struct{ C AdminClient }

// SkillSourceToken is AdminClient's, with a refusal in words.
func (b SkillSourceBroker) SkillSourceToken(ctx context.Context, name string) (string, error) {
	t, err := b.C.SkillSourceToken(ctx, name)
	var ae *AdminError
	if errors.As(err, &ae) {
		return "", contract.Refuse(http.StatusBadGateway, "the broker refused (HTTP %d): %s", ae.Status, ae.Body)
	}
	if err != nil {
		return "", contract.Refuse(http.StatusBadGateway, "the broker did not answer")
	}
	return t, nil
}

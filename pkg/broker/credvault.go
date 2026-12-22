package broker

import (
	"context"
	"errors"
	"net/http"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// DestroySecretBy deletes the vault entry that holds the named secret (POST /secret-destroy), for the person by. The value is never read.
func (c AdminClient) DestroySecretBy(ctx context.Context, name string, by int64) error {
	_, err := c.post(ctx, "/secret-destroy/"+name, map[string]any{"by": by})
	return err
}

// CredentialVault is the broker's admin socket as the Credentials service's vault (pkg/service/integrations Vault): write, meta and destroy, never a read of a value. A broker's
// refusal becomes a refusal in fixed words with its status; the broker's own text is never passed on (it could echo what was sent).
type CredentialVault struct{ C AdminClient }

func vaultWords(err error, what string) error {
	var ae *AdminError
	if errors.As(err, &ae) {
		code := http.StatusBadGateway
		if ae.Status >= 400 && ae.Status < 500 {
			code = http.StatusUnprocessableEntity
		}
		return contract.Refuse(code, "%s: the broker refused it (HTTP %d).", what, ae.Status)
	}
	return contract.Refuse(http.StatusBadGateway, "%s: the broker did not answer.", what)
}

// Write sends a new version of the named secret's field.
func (v CredentialVault) Write(ctx context.Context, name, value string, by int64) error {
	if err := v.C.WriteSecretBy(ctx, name, value, by); err != nil {
		return vaultWords(err, "The value was not saved")
	}
	return nil
}

// Destroy deletes the entry that holds the named secret.
func (v CredentialVault) Destroy(ctx context.Context, name string, by int64) error {
	if err := v.C.DestroySecretBy(ctx, name, by); err != nil {
		return vaultWords(err, "The vault entry was not deleted")
	}
	return nil
}

// Meta is the vault's word on every secret name: its entry's version and time, and the last use.
func (v CredentialVault) Meta(ctx context.Context) (map[string]integrations.ValueMeta, error) {
	ms, err := v.C.SecretMeta(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]integrations.ValueMeta, len(ms))
	for _, m := range ms {
		vm := integrations.ValueMeta{Version: m.Version, LastUsedBy: m.LastUsedBy}
		if m.UpdatedAt != nil {
			vm.UpdatedAt = *m.UpdatedAt
		}
		if m.LastUsedAt != nil {
			vm.LastUsedAt = *m.LastUsedAt
		}
		out[m.Name] = vm
	}
	return out, nil
}

// ToolChecker is the broker as the Tool servers service sees it (pkg/service/integrations ServerChecker): the owner's check of an HTTP server, over the admin socket.
type ToolChecker struct{ C AdminClient }

// CheckServer is AdminClient.CheckServer in the service's terms: the names offered, or the problem (its class and its raw text); err is a broker that does not answer.
func (t ToolChecker) CheckServer(ctx context.Context, server, project string) ([]string, string, string, error) {
	res, err := t.C.CheckServer(ctx, server, project)
	if err != nil {
		return nil, "", "", err
	}
	return res.Tools, res.Class, res.Problem, nil
}

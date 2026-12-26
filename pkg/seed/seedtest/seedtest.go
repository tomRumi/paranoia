// Package seedtest lays an owner's config on a seeded test database: what the owner sets in the GUI, or a box restores from its owner-config export, and the product seed no longer
// brings (the seed split). Two providers with secret names (a key provider for the pi harness, an OAuth provider for the claude harness), their models, the providers' hosts on the tool
// environments, and the deputy-owner on the OAuth provider in its home environment. The providers are public services, by name; no value is a credential.
package seedtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Key and OAuth are the providers Owner adds (OAuth is made last: a test run on "the last provider", dbtest.InsertRun, is on it); OAuthModel is the deputy-owner's model.
const (
	Key        = "openrouter"
	OAuth      = "anthropic-max"
	OAuthModel = "claude-opus-5-5"
)

// Owner adds the owner's config to a database the seed has filled (seed.Apply). Run it once.
func Owner(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	for _, s := range []string{
		`INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('openrouter-key','agent_orchestrator/providers/openrouter','api_key'), ('anthropic-max-token','agent_orchestrator/providers/anthropic','oauth_token')`,
		`INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id,note) VALUES ('openrouter','openai','https://openrouter.ai/api/v1','bearer',(SELECT id FROM ao.secret_refs WHERE name='openrouter-key'),'a key provider (test)')`,
		`INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id,note) VALUES ('anthropic-max','anthropic','https://api.anthropic.com','anthropic_oauth',(SELECT id FROM ao.secret_refs WHERE name='anthropic-max-token'),'an OAuth provider (test)')`,
		`INSERT INTO ao.provider_models(provider_id,model,context_tokens) SELECT id, m, 256000 FROM ao.providers, unnest(ARRAY['cohere/north-mini-code:free','deepseek/deepseek-v4.1-flash']) m WHERE name='openrouter'`,
		`INSERT INTO ao.provider_models(provider_id,model,vision) SELECT id, m, true FROM ao.providers, unnest(ARRAY['claude-haiku-4-5','claude-sonnet-5-5','claude-opus-5-5']) m WHERE name='anthropic-max'`,
		`UPDATE ao.env_versions ev SET egress='[{"host":"openrouter.ai","allowed_in":"both"},{"host":"api.anthropic.com","allowed_in":"both"}]'
			FROM ao.envs e WHERE ev.id=e.current_version_id AND e.name IN ('agent-build','agent-review','agent-browser','deputy-ops') AND ev.egress='[]'`,
		`WITH cur AS (SELECT av.* FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='deputy-owner'),
			nv AS (INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,note,created_by)
				SELECT agent_id,version+1,instructions_md,instructions_sha,(SELECT id FROM ao.providers WHERE name='anthropic-max'),'claude-opus-5-5','high','claude',(SELECT id FROM ao.envs WHERE name='deputy-ops'),
					max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,'the owner''s model (test)',(SELECT id FROM ao.actors WHERE name='system') FROM cur RETURNING id, agent_id)
			UPDATE ao.agents SET current_version_id=nv.id FROM nv WHERE ao.agents.id=nv.agent_id`,
	} {
		if _, err := pool.Exec(context.Background(), s); err != nil {
			t.Fatalf("seedtest.Owner: %s: %v", s, err)
		}
	}
}

#!/usr/bin/env python3
# Mutation check of the broker's and launcher's secret and credential rules (slice 2 review, finding 9: five rules could be broken and the tests stayed green). Each mutant switches
# one rule off by editing a SCRATCH COPY of the tree (never the tree itself) and runs the tests that must notice. BITES = a test went red; STAYS GREEN = the rule can be broken and
# nobody notices (a failure of the suite). A mutant whose text is not found is stale and fails too. BITES means a named test FAILED (ci/engine/judge.py, the judge ci/engine/mutate.py uses too):
# a timeout or a build that does not compile is run again once, then reported UNDECIDED, which fails the run like a mutant that stays green.
# usage (on the box, as ao_ci, CI Postgres up): ci/broker/mutants.py [mutant-id ...]      Exit 1 when any mutant stays green.
import os, shutil, subprocess, sys, time
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'engine'))
from judge import decide, why
SRC = os.path.abspath(os.path.join(os.path.dirname(__file__), '..', '..'))
WORK = '/srv/ao_ci/data/mutants-broker'
ENV = dict(os.environ, PATH='/usr/local/lib/paranoia/go/bin:' + os.environ['PATH'], GOPATH='/srv/ao_ci/gopath', GOFLAGS='-mod=vendor', GOPROXY='off', CGO_ENABLED='0',
           GOCACHE='/srv/ao_ci/gocache', AO_TEST_DSN=os.environ.get('AO_TEST_DSN', 'host=/srv/ao_ci/data/pgsock user=ao_ci dbname=postgres'))
CN, BR, GR, AD, WA, RD, SE, FA = 'pkg/connector/connector.go', 'pkg/broker/broker.go', 'pkg/domain/integrations/credential.go', 'pkg/broker/admin.go', 'pkg/launcher/walls.go', 'pkg/ready/host.go', 'pkg/secrets/secrets.go', 'pkg/broker/factory.go'   # GR: the one rule of which secrets a run or a connector may have (CredentialAllowed), moved out of grant.go
# id, file, old text, new text, package, go test -run regexp that must go red
M = [
 ('redaction-off', BR, 'out, _ := scrubSecrets(b, lr.b.knownSecrets(lr))', 'out, _ := scrubSecrets(b, []string{})', 'pkg/broker', 'TestAGatewayCredentialInACallsArgumentsIsNotStored'),
 # M7.0 (hms): a memory server keeps what it is sent, so a call carrying one of the run's own secret values must not leave (D4); and a run presents ITS agent's token, never another's (D2)
 ('memory-keeps-secret-check-off', 'pkg/broker/gateway.go', 'if g.sg.Keeps && g.lr.carriesSecret(req.Params.Arguments) {', 'if false {', 'pkg/broker', 'TestAMemoryMountPresentsOnlyTheRunsOwnTokensAndTools'),
 ('memory-keeps-unreadable-secret-fails-open', 'pkg/broker/gateway.go', 'if g.sg.Keeps && !g.lr.secretsReadable() {', 'if false {', 'pkg/broker', 'TestACallToAServerThatKeepsNotesIsRefusedWhenASecretCouldNotBeRead'),
 ('memory-token-not-per-agent', 'pkg/broker/grant.go', 'ready.TemplatedRef(ctx, q, *credPath, *credField, project, agent)', 'ready.TemplatedRef(ctx, q, *credPath, *credField, project, "engineer")', 'pkg/broker', 'TestAMemoryMountPresentsOnlyTheRunsOwnTokensAndTools'),
 ('ro-run-uses-the-rw-credential', RD, 'if mode != "rw" && strategy == "source_credential" && ro != nil {', 'if false {', 'pkg/broker', 'TestTheGatewayUsesTheCredentialThatTheModeAndStrategyChoose'),
 ('rw-run-uses-the-ro-credential', RD, 'if mode != "rw" && strategy == "source_credential" && ro != nil {', 'if ro != nil {', 'pkg/broker', 'TestTheGatewayUsesTheCredentialThatTheModeAndStrategyChoose'),
 ('runenv-for-a-run-that-is-over', AD, 'if status != "starting" && status != "running" && ', 'if false && status != "" && ', 'pkg/broker', 'TestRunEnvIsRefusedAfterTheGrantEnded'),
 ('key-on-the-argv', WA, 'rs.SecretEnv = append(rs.SecretEnv, k)', 'rs.Env = append(rs.Env, k+"="+sec.Env[k])', 'pkg/launcher', 'TestTheProviderKeyTravelsInTheClientsEnvironment'),
 ('lost-write-not-marked-unknown', BR, "UPDATE ao.tool_calls SET status='unknown', refusal=", "UPDATE ao.tool_calls SET status='sent', refusal=", 'pkg/broker', 'TestTheBrokerKilledMidWrite'),
 ('connector-only-secret-given', GR, 'if c.ConnectorOnly && !forConnector {', 'if false {', 'pkg/broker', 'TestAGrantNeverNamesAConnectorOnlySecretOrAnotherProjectsSecret'),
 ('another-projects-secret-given', GR, 'if owner := ProjectOfVault(c.Vault); c.Vault.Mount == "projects" && owner != project {', 'if owner := ProjectOfVault(c.Vault); c.Vault.Mount == "projects" && false && owner != project {', 'pkg/broker', 'TestAGrantNeverNamesAConnectorOnlySecretOrAnotherProjectsSecret'),
 ('connector-keeps-the-brokers-environment', CN, 'env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}', 'env := append(os.Environ(), "LANG=C.UTF-8")', 'pkg/connector', 'TestSecretsReachOnlyTheConnectorProcess'),
 ('connector-output-not-redacted', CN, 'hide := redact.New(values...)', 'hide := redact.New()', 'pkg/connector', 'TestSecretsReachOnlyTheConnectorProcess'),
 ('connector-runs-from-a-writable-path', CN, 'if fi.Mode().Perm()&0o022 != 0 {', 'if false {', 'pkg/connector', 'TestTheConnectorRunsOnlyFromARootOwnedPath'),
 ('connector-answer-not-checked', CN, 'if err := Validate(verb, out); err != nil {', 'if false {', 'pkg/connector', 'TestARequestOrAnAnswerThatBreaksTheContractIsRefused'),
 ('connector-input-not-checked', CN, 'if s, _ := req[f].(string); s == "" {', 'if false {', 'pkg/connector', 'TestARequestOrAnAnswerThatBreaksTheContractIsRefused'),
 ('connector-timeout-not-reported', CN, 'if err != nil && cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {', 'if false {', 'pkg/connector', 'TestAHangingConnectorIsKilledAtTheTimeout'),
 ('connector-gets-another-projects-secret', GR, 'if owner := ProjectOfVault(c.Vault); c.Vault.Mount == "projects" && owner != project {', 'if owner := ProjectOfVault(c.Vault); c.Vault.Mount == "projects" && false && owner != project {', 'pkg/broker', 'TestAConnectorCallThatIsNotAllowedIsRefusedInWords'),
 ('connector-secret-not-handed-over', 'pkg/broker/connector.go', 'out[env] = v', 'out[env], _ = "", v', 'pkg/broker', 'TestTheAdminSocketRunsTheProjectsConnectorWithItsSecretsOnly'),
 ('secret-write-from-the-cache', SE, 'cur, v, err := reader.ReadEntryFresh(ctx, mount, path)', 'cur, v, err := reader.ReadEntry(ctx, mount, path)', 'pkg/broker', 'TestAStaleCachedCopyNeverDecidesAWrite'),
 ('secret-write-without-check-and-set', SE, 'nv, err := writer.Write(ctx, mount, path, fields, ver)', 'nv, err := writer.Write(ctx, mount, path, fields, ver-ver-1)', 'pkg/broker', 'TestAChangeBetweenReadAndWriteIsMergedNotOverwritten'),
]
def sh(cmd, cwd, timeout=600):
    try:
        r = subprocess.run(cmd, shell=True, cwd=cwd, env=ENV, capture_output=True, text=True, timeout=timeout)
        return r.returncode, r.stdout + r.stderr
    except subprocess.TimeoutExpired:
        return 124, 'timeout'
if __name__ == '__main__':
    only = set(sys.argv[1:])
    shutil.rmtree(WORK, ignore_errors=True)
    shutil.copytree(SRC, WORK, ignore=shutil.ignore_patterns('.git', 'bin'), symlinks=True)
    rc, out = sh('go test -count=1 -run "TestAGatewayCredential|TestTheProviderKey|TestRunEnvIsRefused|TestAGrantNever" ./pkg/broker ./pkg/launcher', WORK)
    print('control (unmutated copy): rc', rc, out.strip().splitlines()[-1][:100], flush=True)
    if rc:
        sys.exit(2)
    stays = 0
    for mid, f, old, new, pk, run in M:
        if only and mid not in only:
            continue
        path = os.path.join(WORK, f)
        orig = open(os.path.join(SRC, f)).read()
        if old not in orig:
            print(f'{mid}: PATTERN NOT FOUND in {f} (the mutant is stale)'); stays += 1; continue
        open(path, 'w').write(orig.replace(old, new, 1)); t0 = time.time()
        v, rc, out = decide(lambda: sh(f'go test -count=1 -run "{run}" -timeout 300s ./{pk}', WORK, 400))
        open(path, 'w').write(orig)
        first = why(rc, out) if v == 'undecided' else next((l for l in out.splitlines() if l.startswith('--- FAIL') or 'panic:' in l), '')[:100]
        if v != 'fail':
            stays += 1
        label = {'fail': 'BITES', 'pass': 'STAYS GREEN', 'undecided': 'UNDECIDED'}[v]
        print(f'{label:12} {mid}: {first} ({int(time.time() - t0)}s)', flush=True)
    print('MUTANTS DONE:', 'every mutant was noticed' if stays == 0 else f'{stays} mutant(s) stay green or undecided')
    sys.exit(1 if stays else 0)

package contract

// MethodNotServed is the broker's refusal text for a request that is not a tool call or a listing of tools (pkg/broker guardMethods). The client of every run sends such a request at its
// start (server/discover to each server) as protocol negotiation: it is no action of the agent, so the owner's pages do not count or list it as a refusal.
const MethodNotServed = "method is not served"

// ProbeMethod is the one unserved method that is a probe: the client's own negotiation. Any other unserved method (resources/read, say) carries the same refusal text and is something
// the run asked for, so it stays a refusal.
const ProbeMethod = "server/discover"

// ProbeSQL is the WHERE part (rows of ao.tool_calls, no alias) for those probes; NotProbeSQL is its other half, and AgentRefusedSQL the refusals of something an agent did.
const (
	ProbeSQL        = `(status='refused' AND refusal='` + MethodNotServed + `' AND tool='` + ProbeMethod + `')`
	NotProbeSQL     = `NOT ` + ProbeSQL
	AgentRefusedSQL = `status='refused' AND ` + NotProbeSQL
)

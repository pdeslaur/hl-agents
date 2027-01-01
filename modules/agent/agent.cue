package agent

import (
	"github.com/pdeslaur/hl/schema"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// #Agent is an independently deployable agent workload placed on a host
// running agents.fleet. Applied via `hl agent apply <name>`.
#Agent: {
	schema.#Workload
	fleet.#Agent
	module: "agents.agent"
	name:   string
	// Fleet user owning the agent config file and hl-agentd user unit.
	user: *"agents" | string
	// Fleet user's uid, which selects the processes that can get the agent's
	// SPIFFE identity. With another uid than the fleet's, the agent's runs get no
	// token with agentIdentities, and the user with that uid could get the
	// identity.
	uid: *3000 | (int & >=1000)
	// Fleet home directory containing config/agents/.
	home: *"/var/lib/hl-agents" | (string & =~"^/")
	// Always exported, because an agent can't see the fleet's agentIdentities. Any
	// process of the fleet user can get the identity, even with the option off.
	#exports: spiffe: identities: agent: (name): "user@\(uid).service"
}

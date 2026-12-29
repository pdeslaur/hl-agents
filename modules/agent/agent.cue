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
	// Fleet home directory containing config/agents/.
	home: *"/var/lib/hl-agents" | (string & =~"^/")
	// Always exported, because an agent can't see the fleet's agentIdentities.
	#exports: spiffe: delegated: agent: (name): {}
}

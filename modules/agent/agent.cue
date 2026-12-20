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
	// Fleet user owning the agent config file and hl-agentd user unit.
	user: *"agents" | string
	// Fleet home directory containing config/agents/.
	home: *"/var/lib/hl-agents" | (string & =~"^/")
}

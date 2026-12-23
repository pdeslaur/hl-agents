// Package standard registers this module's embedded CUE and host modules.
// Blank-import it alongside hl/modules/standard in a custom hl binary.
package standard

import (
	_ "github.com/pdeslaur/hl-agents"

	_ "github.com/pdeslaur/hl-agents/modules/agent"
	_ "github.com/pdeslaur/hl-agents/modules/fleet"
)

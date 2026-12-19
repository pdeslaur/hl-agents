// Package standard registers this module's embedded CUE and host modules.
// Blank-import it alongside hl/modules/standard in a custom hl binary.
package standard

import (
	// Register the embedded CUE module.
	_ "github.com/pdeslaur/hl-agents"

	// Host modules.
	_ "github.com/pdeslaur/hl-agents/modules/fleet"
)

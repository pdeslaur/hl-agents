// Package agents embeds this module's CUE definitions and registers them with
// hl, so a custom hl binary serves github.com/pdeslaur/hl-agents@v0 to specs
// without a CUE registry.
package agents

import (
	"embed"

	"github.com/pdeslaur/hl"
)

// CUE is the CUE module github.com/pdeslaur/hl-agents@v0.
//
//go:embed cue.mod/module.cue modules/*/*.cue
var CUE embed.FS

func init() {
	hl.RegisterCUE(CUE)
}

// Command hl is a custom hl binary with every standard hl module plus
// hl-agents.
package main

import (
	"github.com/pdeslaur/hl/cli"
	_ "github.com/pdeslaur/hl/modules/standard"

	_ "github.com/pdeslaur/hl-agents/standard"
)

func main() { cli.Main() }

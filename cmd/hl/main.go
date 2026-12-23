// Command hl is an hl binary with every standard hl module plus hl-agents.
package main

import (
	"github.com/pdeslaur/hl/cli"
	_ "github.com/pdeslaur/hl/modules/standard"

	_ "github.com/pdeslaur/hl-agents/modules/standard"
)

func main() { cli.Main() }

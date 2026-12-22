package lab

import (
	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/schema"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

hl.#Lab

hosts: mini01: {
	platform: schema.#MicroOS & {arch: "amd64"}
	ssh: host: "mini01.philde.net"
	modules: {
		"fleet": fleet.#Fleet & {
			agents: {
				"homelab-claude": {
					image:    "ghcr.io/pdeslaur/agent-claude:latest"
					model:    "claude-opus"
					command:  ["claude"]
					repos:    ["pdeslaur/homelab", "pdeslaur/hl"]
					ttl:      "30m"
					dailyCap: 10
					keepOpen: true
					oauth: {
						hostPath:  "/var/lib/hl-agents/oauth/claude/.credentials.json"
						guestPath: "/root/.claude/.credentials.json"
					}
				}
			}
		}
	}
}

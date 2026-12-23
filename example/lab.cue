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
					clis: [{
						image:   "ghcr.io/pdeslaur/agent-claude:latest"
						model:   "claude-opus"
						command: ["claude"]
						oauth: {
							hostPath:  "/var/lib/hl-agents/oauth/claude/.credentials.json"
							guestPath: "/root/.claude/.credentials.json"
						}
					}]
					repos:    ["pdeslaur/homelab", "pdeslaur/hl"]
					ttl:      "30m"
					rateLimits: [{limit: 3, per: "1h"}, {limit: 10, per: "24h"}]
					keepOpen: "2m"
				}
			}
		}
	}
}

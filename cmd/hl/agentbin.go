package main

import (
	"embed"

	"github.com/pdeslaur/hl"
)

//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags=-s -o bin/hl-agent-linux-arm github.com/pdeslaur/hl/cmd/hl-agent && gzip -9c < bin/hl-agent-linux-arm > bin/hl-agent-linux-arm.gz && rm bin/hl-agent-linux-arm"
//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags=-s -o bin/hl-agent-linux-arm64 github.com/pdeslaur/hl/cmd/hl-agent && gzip -9c < bin/hl-agent-linux-arm64 > bin/hl-agent-linux-arm64.gz && rm bin/hl-agent-linux-arm64"
//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags=-s -o bin/hl-agent-linux-amd64 github.com/pdeslaur/hl/cmd/hl-agent && gzip -9c < bin/hl-agent-linux-amd64 > bin/hl-agent-linux-amd64.gz && rm bin/hl-agent-linux-amd64"
//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags=-s -o bin/hlet-linux-arm64 github.com/pdeslaur/hl/cmd/hlet && gzip -9c < bin/hlet-linux-arm64 > bin/hlet-linux-arm64.gz && rm bin/hlet-linux-arm64"
//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags=-s -o bin/hlet-linux-amd64 github.com/pdeslaur/hl/cmd/hlet && gzip -9c < bin/hlet-linux-amd64 > bin/hlet-linux-amd64.gz && rm bin/hlet-linux-amd64"
//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags=-s -o bin/hl-agentd-linux-amd64 github.com/pdeslaur/hl-agents/cmd/hl-agentd && gzip -9c < bin/hl-agentd-linux-amd64 > bin/hl-agentd-linux-amd64.gz && rm bin/hl-agentd-linux-amd64"
//go:generate sh -c "CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags=-s -o bin/hl-agentctl-linux-amd64 github.com/pdeslaur/hl-agents/cmd/hl-agentctl && gzip -9c < bin/hl-agentctl-linux-amd64 > bin/hl-agentctl-linux-amd64.gz && rm bin/hl-agentctl-linux-amd64"

//go:embed bin
var agentBins embed.FS

func init() {
	hl.RegisterAgentBins(agentBins)
}

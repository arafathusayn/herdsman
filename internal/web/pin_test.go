package web

import (
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrpin"
)

var (
	pinnedHerdrVersion  = herdrpin.Version()
	pinnedHerdrProtocol = herdrpin.Protocol()
)

func pinnedPong() herdr.Pong {
	return herdr.Pong{Version: pinnedHerdrVersion, Protocol: pinnedHerdrProtocol}
}

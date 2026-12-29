package module

import (
	"testing"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

func TestPorts(t *testing.T) {
	for _, one := range []struct {
		protocol, port string
		from, to       int
		wrong          bool
	}{{"tcp", "443", 443, 443, false}, {"udp", "8000-8010", 8000, 8010, false}, {"any", "", 0, 65535, false}, {"all", "0-65535", 0, 65535, false},
		{"tcp", "10-5", 0, 0, true}, {"tcp", "70000", 0, 0, true}, {"any", "443", 0, 0, true}, {"ALL", "1-100", 0, 0, true}} {
		from, to, err := Ports("rules[0]", contract.Rule{Protocol: one.protocol, Port: one.port})
		if from != one.from || to != one.to || protocol.Is(err, protocol.InvalidRequest) != one.wrong {
			t.Fatalf("%+v: %d %d %v", one, from, to, err)
		}
	}
}

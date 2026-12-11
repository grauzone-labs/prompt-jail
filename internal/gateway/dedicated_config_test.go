package gateway

import (
	"net/netip"
	"strings"
	"testing"
)

func TestGatewayRejectsInvalidDedicatedPortConfiguration(t *testing.T) {
	tests := []struct {
		name   string
		config Config
		want   string
	}{
		{
			"DNS port collision",
			Config{TCPForwards: []TCPForward{{ListenPort: 53, Host: "db.example", Port: 5432}}},
			"port 53, which is already used by DNS",
		},
		{
			"TLS port collision",
			Config{WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("192.0.2.7:443")}}},
			"port 443, which is already used by TLS",
		},
		{
			"HTTP port collision",
			Config{TCPForwards: []TCPForward{{ListenPort: 80, Host: "db.example", Port: 5432}}},
			"port 80, which is already used by HTTP",
		},
		{
			"dedicated port collision",
			Config{
				TCPForwards:         []TCPForward{{ListenPort: 11434, Host: "db.example", Port: 5432}},
				WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("192.0.2.7:11434")}},
			},
			`port 11434, which is already used by TCP forward for "db.example"`,
		},
		{
			"duplicate workstation name",
			Config{WorkstationServices: []WorkstationService{
				{Name: "model", Destination: netip.MustParseAddrPort("192.0.2.7:11434")},
				{Name: "MODEL", Destination: netip.MustParseAddrPort("192.0.2.7:11435")},
			}},
			`workstation service "model" is configured more than once`,
		},
		{
			"forward to a reserved name",
			Config{TCPForwards: []TCPForward{{ListenPort: 15432, Host: "model.workstation.internal", Port: 5432}}},
			"is reserved for workstation services: replace this entry with a workstation service grant",
		},
		{
			"forward to a container runtime alias",
			Config{TCPForwards: []TCPForward{{ListenPort: 15432, Host: "HOST.CONTAINERS.INTERNAL.", Port: 5432}}},
			"is a reserved container runtime alias: configure a workstation service",
		},
		{
			"forward to a numeric address",
			Config{TCPForwards: []TCPForward{{ListenPort: 15432, Host: "192.0.2.1", Port: 5432}}},
			"use a DNS host name for the destination",
		},
		{
			"workstation name with two labels",
			Config{WorkstationServices: []WorkstationService{{Name: "model.example", Destination: netip.MustParseAddrPort("192.0.2.7:11434")}}},
			"must be one DNS label",
		},
		{
			"workstation loopback",
			Config{WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("[::ffff:127.0.0.1]:11434")}}},
			"is a loopback address",
		},
		{
			"workstation address on the gateway",
			Config{WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("192.0.2.8:11434")}}},
			"is an address of the machine running the gateway",
		},
		{
			"workstation metadata address",
			Config{WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("169.254.169.254:11434")}}},
			"the link-local instance metadata address is reserved",
		},
		{
			"workstation IPv6 link-local address",
			Config{WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("[fe80::1]:11434")}}},
			"use a unicast workstation address that can be used without an IPv6 zone",
		},
		{
			"zoned workstation address",
			Config{WorkstationServices: []WorkstationService{{Name: "model", Destination: netip.MustParseAddrPort("[fe80::1%test]:11434")}}},
			"specify an address without an IPv6 zone",
		},
		{
			"full mode without an audit writer",
			Config{Mode: ModeFull},
			"network mode full requires a writer for audit events",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.config.Addresses = []netip.Addr{loopback}
			tt.config.Ports = StandardPorts()
			g, err := startWithInterfaceAddresses(tt.config, defaultLimits, func() ([]netip.Addr, error) {
				return []netip.Addr{loopback, netip.MustParseAddr("192.0.2.8")}, nil
			})
			if err == nil {
				g.Close()
				t.Fatal("the gateway started with invalid configuration")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("startup error = %q, want %q", err, tt.want)
			}
		})
	}
}

package discovery

import (
	"net"
	"testing"

	"github.com/grandcat/zeroconf"
)

func TestCandidateFromThinginoMDNS(t *testing.T) {
	entry := &zeroconf.ServiceEntry{
		ServiceRecord: zeroconf.ServiceRecord{Instance: "galeria", Service: "_thingino._tcp", Domain: "local"},
		HostName:      "galeria.local.",
		Port:          80,
		Text: []string{
			"product=personal_campan_t31x_gc2053_atbm6031",
			"version=ciao+b16d546",
			"streamer=prudynt",
		},
		AddrIPv4: []net.IP{net.ParseIP("192.168.1.90")},
		AddrIPv6: []net.IP{net.ParseIP("fe80::1")},
	}

	c := candidateFromMDNS(entry, BackendThingino)
	if len(c.Backends) != 1 || c.Backends[0] != BackendThingino {
		t.Errorf("backends = %v; want [thingino]", c.Backends)
	}
	if c.Name != "galeria" || c.Host != "192.168.1.90" || c.Hostname != "galeria.local" {
		t.Errorf("identity = %+v", c)
	}
	if c.Port != 80 || c.Product == "" || c.Version != "ciao+b16d546" || c.Streamer != "prudynt" {
		t.Errorf("Thingino fields = %+v", c)
	}
}

func TestCandidateFromRTSPMDNS(t *testing.T) {
	entry := &zeroconf.ServiceEntry{
		ServiceRecord: zeroconf.ServiceRecord{Instance: "calle", Service: "_rtsp._tcp", Domain: "local"},
		HostName:      "calle.local.",
		Port:          554,
		AddrIPv4:      []net.IP{net.ParseIP("192.168.1.93")},
	}

	c := candidateFromMDNS(entry, BackendRTSP)
	if c.RTSPPort != 554 || c.Port != 0 {
		t.Errorf("ports = %d/%d; want RTSP 554 and no HTTP port", c.RTSPPort, c.Port)
	}
	if c.Host != "192.168.1.93" || c.Hostname != "calle.local" {
		t.Errorf("identity = %+v", c)
	}
}

func TestCandidateFromMDNSPrefersIPv4(t *testing.T) {
	entry := &zeroconf.ServiceEntry{
		ServiceRecord: zeroconf.ServiceRecord{Instance: "cam", Service: "_thingino._tcp"},
		Port:          80,
		AddrIPv4:      []net.IP{net.ParseIP("192.168.1.50")},
		AddrIPv6:      []net.IP{net.ParseIP("fe80::50")},
	}
	c := candidateFromMDNS(entry, BackendThingino)
	if c.Host != "192.168.1.50" {
		t.Errorf("host = %q; want IPv4", c.Host)
	}
}

func TestParseTXT(t *testing.T) {
	got := parseTXT([]string{"version=ciao+b16d546", "streamer=prudynt", "product=a=b", "junk", "=empty"})
	if got["version"] != "ciao+b16d546" || got["streamer"] != "prudynt" || got["product"] != "a=b" {
		t.Errorf("parseTXT = %v", got)
	}
	if _, ok := got[""]; ok {
		t.Error("parseTXT kept an empty key")
	}
}

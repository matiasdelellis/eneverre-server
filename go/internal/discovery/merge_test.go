package discovery

import "testing"

func TestMergeCandidates(t *testing.T) {
	in := []Candidate{
		{
			Backends: []Backend{BackendThingino},
			Name:     "galeria",
			Host:     "192.168.1.90",
			Hostname: "galeria.local",
			Port:     80,
			Product:  "personal_campan_t31x_gc2053_atbm6031",
			Version:  "ciao+b16d546",
			Streamer: "prudynt",
		},
		{
			Backends: []Backend{BackendRTSP},
			Name:     "galeria",
			Host:     "192.168.1.90",
			Hostname: "galeria.local",
			RTSPPort: 554,
		},
		{
			Backends:   []Backend{BackendONVIF},
			Name:       "galeria",
			Host:       "192.168.1.90",
			Port:       80,
			ONVIFXAddr: "http://192.168.1.90/onvif/device_service",
			ONVIFTypes: []string{"dn:NetworkVideoTransmitter"},
		},
	}

	got := mergeCandidates(in)
	if len(got) != 1 {
		t.Fatalf("merge returned %d candidates, want 1: %+v", len(got), got)
	}
	c := got[0]
	if len(c.Backends) != 3 || c.Backends[0] != BackendThingino || c.Backends[1] != BackendONVIF || c.Backends[2] != BackendRTSP {
		t.Errorf("backends = %v; want [thingino onvif rtsp]", c.Backends)
	}
	if c.Product != "personal_campan_t31x_gc2053_atbm6031" || c.Version != "ciao+b16d546" || c.Streamer != "prudynt" {
		t.Errorf("Thingino TXT lost: %+v", c)
	}
	if c.Port != 80 || c.RTSPPort != 554 {
		t.Errorf("ports = %d/%d; want 80/554", c.Port, c.RTSPPort)
	}
	if c.ONVIFXAddr == "" {
		t.Error("ONVIF XAddr lost")
	}
}

func TestMergeCandidatesByHostname(t *testing.T) {
	in := []Candidate{
		{Backends: []Backend{BackendThingino}, Name: "galeria", Host: "192.168.1.90", Hostname: "galeria.local", Port: 80},
		{Backends: []Backend{BackendONVIF}, Name: "galeria", Host: "galeria.local", Port: 80, ONVIFXAddr: "http://galeria.local/onvif/device_service"},
	}
	got := mergeCandidates(in)
	if len(got) != 1 {
		t.Fatalf("merge returned %d candidates, want 1: %+v", len(got), got)
	}
	if got[0].Host != "192.168.1.90" {
		t.Errorf("host = %q; want the mDNS IPv4 address", got[0].Host)
	}
}

func TestMergeCandidatesKeepsDifferentDevices(t *testing.T) {
	in := []Candidate{
		{Backends: []Backend{BackendThingino}, Name: "galeria", Host: "192.168.1.90", Port: 80},
		{Backends: []Backend{BackendThingino}, Name: "calle", Host: "192.168.1.93", Port: 80},
	}
	got := mergeCandidates(in)
	if len(got) != 2 {
		t.Fatalf("merge returned %d candidates, want 2", len(got))
	}
	if got[0].Name != "calle" || got[1].Name != "galeria" {
		t.Errorf("candidates not sorted by name: %+v", got)
	}
}

func TestDedupeStrings(t *testing.T) {
	got := dedupeStrings([]string{"a", " a ", "", "b", "a"})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("dedupeStrings = %v; want [a b]", got)
	}
}

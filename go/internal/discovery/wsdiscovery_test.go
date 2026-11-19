package discovery

import "testing"

const probeMatchesSample = `<?xml version="1.0" encoding="UTF-8"?>
<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://www.w3.org/2003/05/soap-envelope"
 xmlns:wsa="http://schemas.xmlsoap.org/ws/2004/08/addressing"
 xmlns:wsd="http://schemas.xmlsoap.org/ws/2005/04/discovery"
 xmlns:dn="http://www.onvif.org/ver10/network/wsdl">
 <SOAP-ENV:Body>
  <wsd:ProbeMatches>
   <wsd:ProbeMatch>
    <wsa:EndpointReference><wsa:Address>urn:uuid:1234</wsa:Address></wsa:EndpointReference>
    <wsd:Types>dn:NetworkVideoTransmitter</wsd:Types>
    <wsd:Scopes>onvif://www.onvif.org/name/Front%20Door onvif://www.onvif.org/hardware/Example</wsd:Scopes>
    <wsd:XAddrs>http://192.168.1.50/onvif/device_service</wsd:XAddrs>
   </wsd:ProbeMatch>
   <wsd:ProbeMatch>
    <wsa:EndpointReference><wsa:Address>urn:uuid:5678</wsa:Address></wsa:EndpointReference>
    <wsd:Types>dn:NetworkVideoTransmitter</wsd:Types>
    <wsd:Scopes>onvif://www.onvif.org/type/NetworkVideoTransmitter</wsd:Scopes>
    <wsd:XAddrs>http://192.168.1.51:8080/onvif/device_service</wsd:XAddrs>
   </wsd:ProbeMatch>
  </wsd:ProbeMatches>
 </SOAP-ENV:Body>
</SOAP-ENV:Envelope>`

func TestParseProbeMatches(t *testing.T) {
	got := parseProbeMatches([]byte(probeMatchesSample))
	if len(got) != 2 {
		t.Fatalf("parseProbeMatches returned %d devices, want 2: %+v", len(got), got)
	}
	if got[0].Host != "192.168.1.50" || got[0].Port != 80 || got[0].Name != "Front Door" {
		t.Errorf("first match = %+v", got[0])
	}
	if got[0].ONVIFXAddr != "http://192.168.1.50/onvif/device_service" {
		t.Errorf("first XAddr = %q", got[0].ONVIFXAddr)
	}
	if got[1].Host != "192.168.1.51" || got[1].Port != 8080 || got[1].Name != "192.168.1.51" {
		t.Errorf("second match = %+v", got[1])
	}
}

func TestSplitXAddr(t *testing.T) {
	cases := []struct {
		in   string
		host string
		port int
		ok   bool
	}{
		{"http://192.168.1.50/onvif/device_service", "192.168.1.50", 80, true},
		{"https://cam.local/onvif/device_service", "cam.local", 443, true},
		{"http://192.168.1.50:8080/onvif/device_service", "192.168.1.50", 8080, true},
		{"192.168.1.50/onvif/device_service", "192.168.1.50", 80, true},
		{"not a url", "", 0, false},
	}
	for _, tc := range cases {
		host, port, ok := splitXAddr(tc.in)
		if host != tc.host || port != tc.port || ok != tc.ok {
			t.Errorf("splitXAddr(%q) = (%q, %d, %v); want (%q, %d, %v)", tc.in, host, port, ok, tc.host, tc.port, tc.ok)
		}
	}
}

func TestNameFromScopes(t *testing.T) {
	scopes := "onvif://www.onvif.org/type/NetworkVideoTransmitter onvif://www.onvif.org/name/Galer%C3%ADa"
	if got := nameFromScopes(scopes); got != "Galería" {
		t.Errorf("nameFromScopes = %q; want Galería", got)
	}
	if got := nameFromScopes("onvif://www.onvif.org/type/NetworkVideoTransmitter"); got != "" {
		t.Errorf("nameFromScopes without a name = %q; want empty", got)
	}
}

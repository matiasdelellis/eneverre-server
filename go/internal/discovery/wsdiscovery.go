package discovery

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	wsDiscoveryGroup = "239.255.255.250:3702"
	wsProbeTypes     = "dn:NetworkVideoTransmitter"
)

// probeONVIF sends a WS-Discovery Probe and collects ProbeMatches until ctx
// expires. WS-Discovery responses are normally unicast back to the probe's
// source port, so one UDP socket is enough to hear every device on the LAN.
func probeONVIF(ctx context.Context) ([]Candidate, []string) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, []string{"WS-Discovery: " + err.Error()}
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	dst, err := net.ResolveUDPAddr("udp4", wsDiscoveryGroup)
	if err != nil {
		return nil, []string{"WS-Discovery: " + err.Error()}
	}
	probe := buildProbe(uuid.NewString())
	if _, err := conn.WriteToUDP(probe, dst); err != nil {
		if ctx.Err() == nil {
			return nil, []string{"WS-Discovery: " + err.Error()}
		}
		return nil, nil
	}
	// A second probe improves the odds on lossy Wi-Fi; duplicate matches are
	// deduplicated by XAddr below.
	if _, err := conn.WriteToUDP(probe, dst); err != nil && ctx.Err() == nil {
		// The first one already went out; keep listening.
		_ = err
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	} else {
		_ = conn.SetReadDeadline(time.Now().Add(DefaultTimeout))
	}

	seen := make(map[string]Candidate)
	buf := make([]byte, 64*1024)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			// Deadline, closed socket or a transient read error: the scan is
			// best-effort and whatever was collected is still useful.
			break
		}
		for _, c := range parseProbeMatches(buf[:n]) {
			if c.ONVIFXAddr == "" {
				continue
			}
			if _, ok := seen[c.ONVIFXAddr]; ok {
				continue
			}
			seen[c.ONVIFXAddr] = c
		}
	}

	out := make([]Candidate, 0, len(seen))
	for _, c := range seen {
		out = append(out, c)
	}
	return out, nil
}

func buildProbe(messageID string) []byte {
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope"
            xmlns:w="http://schemas.xmlsoap.org/ws/2004/08/addressing"
            xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery"
            xmlns:dn="http://www.onvif.org/ver10/network/wsdl">
  <e:Header>
    <w:MessageID>uuid:%s</w:MessageID>
    <w:To e:mustUnderstand="true">urn:schemas-xmlsoap-org:ws:2005:04:discovery</w:To>
    <w:Action e:mustUnderstand="true">http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</w:Action>
  </e:Header>
  <e:Body>
    <d:Probe>
      <d:Types>%s</d:Types>
    </d:Probe>
  </e:Body>
</e:Envelope>`, messageID, wsProbeTypes))
}

type wsEnvelope struct {
	Body struct {
		ProbeMatches struct {
			ProbeMatch []wsProbeMatch `xml:"ProbeMatch"`
		} `xml:"ProbeMatches"`
	} `xml:"Body"`
}

type wsProbeMatch struct {
	EndpointReference struct {
		Address string `xml:"Address"`
	} `xml:"EndpointReference"`
	Types  string `xml:"Types"`
	Scopes string `xml:"Scopes"`
	XAddrs string `xml:"XAddrs"`
}

func parseProbeMatches(data []byte) []Candidate {
	var envelope wsEnvelope
	if err := xml.Unmarshal(data, &envelope); err != nil {
		return nil
	}

	var out []Candidate
	for _, match := range envelope.Body.ProbeMatches.ProbeMatch {
		for _, xaddr := range strings.Fields(match.XAddrs) {
			host, port, ok := splitXAddr(xaddr)
			if !ok {
				continue
			}
			name := nameFromScopes(match.Scopes)
			if name == "" {
				name = host
			}
			out = append(out, Candidate{
				Backends:    []Backend{BackendONVIF},
				Name:        name,
				Host:        host,
				Port:        port,
				ONVIFXAddr:  xaddr,
				ONVIFScopes: strings.Fields(match.Scopes),
				ONVIFTypes:  strings.Fields(match.Types),
			})
		}
	}
	return out
}

// splitXAddr parses an ONVIF XAddr such as
// "http://192.168.1.50/onvif/device_service" into host and port.
func splitXAddr(xaddr string) (host string, port int, ok bool) {
	if !strings.Contains(xaddr, "://") {
		xaddr = "http://" + xaddr
	}
	u, err := url.Parse(xaddr)
	if err != nil || u.Hostname() == "" {
		return "", 0, false
	}
	host = normalizeHost(u.Hostname())
	port = 80
	if u.Scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		if parsed, err := strconv.Atoi(p); err == nil && parsed > 0 {
			port = parsed
		}
	}
	return host, port, true
}

// nameFromScopes pulls the friendly name from the ONVIF scope list, e.g.
// "onvif://www.onvif.org/name/Front%20Door". Devices that don't publish one
// fall back to the host address in the caller.
func nameFromScopes(scopes string) string {
	const prefix = "onvif://www.onvif.org/name/"
	for _, scope := range strings.Fields(scopes) {
		if !strings.HasPrefix(scope, prefix) {
			continue
		}
		name := strings.TrimPrefix(scope, prefix)
		if decoded, err := url.PathUnescape(name); err == nil {
			name = decoded
		}
		return strings.TrimSpace(name)
	}
	return ""
}

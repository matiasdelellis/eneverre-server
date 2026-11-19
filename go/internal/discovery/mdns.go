package discovery

import (
	"context"
	"net"
	"strings"

	"github.com/grandcat/zeroconf"
)

// maxMDNSCandidates caps one browse so a busy network (especially with
// _rtsp._tcp, which printers and other devices also use) can't produce an
// unbounded response.
const maxMDNSCandidates = 128

// browseMDNS browses one DNS-SD service until ctx expires. The library closes
// the entries channel when the context is done, so ranging over it is enough.
func browseMDNS(ctx context.Context, service string, backend Backend) ([]Candidate, []string) {
	resolver, err := zeroconf.NewResolver()
	if err != nil {
		return nil, []string{"mDNS " + service + ": " + err.Error()}
	}
	entries := make(chan *zeroconf.ServiceEntry, 32)
	if err := resolver.Browse(ctx, service, "local.", entries); err != nil {
		return nil, []string{"mDNS " + service + ": " + err.Error()}
	}

	out := make([]Candidate, 0, 8)
	for entry := range entries {
		if entry == nil {
			continue
		}
		c := candidateFromMDNS(entry, backend)
		if c.Host == "" {
			continue
		}
		out = append(out, c)
		if len(out) >= maxMDNSCandidates {
			break
		}
	}
	return out, nil
}

func candidateFromMDNS(entry *zeroconf.ServiceEntry, backend Backend) Candidate {
	c := Candidate{
		Backends: []Backend{backend},
		Name:     strings.TrimSpace(entry.Instance),
		Hostname: normalizeHost(entry.HostName),
		Host:     firstIP(entry.AddrIPv4, entry.AddrIPv6),
	}
	if c.Host == "" {
		c.Host = c.Hostname
	}
	if c.Name == "" {
		c.Name = c.Hostname
	}

	switch backend {
	case BackendThingino:
		c.Port = entry.Port
		if c.Port == 0 {
			c.Port = 80
		}
		txt := parseTXT(entry.Text)
		c.Product = txt["product"]
		c.Version = txt["version"]
		c.Streamer = txt["streamer"]
	case BackendRTSP:
		c.RTSPPort = entry.Port
		if c.RTSPPort == 0 {
			c.RTSPPort = 554
		}
	}
	return c
}

func firstIP(v4, v6 []net.IP) string {
	for _, ip := range v4 {
		if ip != nil {
			return normalizeHost(ip.String())
		}
	}
	for _, ip := range v6 {
		if ip != nil {
			return normalizeHost(ip.String())
		}
	}
	return ""
}

func parseTXT(text []string) map[string]string {
	out := make(map[string]string, len(text))
	for _, item := range text {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		out[key] = strings.TrimSpace(value)
	}
	return out
}

// Package discovery finds cameras on the local network without credentials.
//
// It combines three sources:
//   - mDNS _thingino._tcp, advertised by Thingino firmware (product, version,
//     streamer and HTTP port);
//   - mDNS _rtsp._tcp, a best-effort hint for generic RTSP cameras;
//   - ONVIF WS-Discovery, for cameras exposing an ONVIF device service.
//
// Discovery is unauthenticated and link-local: it only returns candidates for
// the admin wizard, which still has to probe the device and collect credentials
// before creating a camera. A device that appears through several sources is
// merged into one candidate with a list of possible backends.
package discovery

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultTimeout bounds one full scan. mDNS responders can answer over a
// couple of query rounds (the library's first periodic re-query is at 4s), so
// five seconds captures most of a LAN without making the wizard feel stuck.
// The HTTP handler uses it so a broken multicast network can't hold the
// request open indefinitely.
const DefaultTimeout = 5 * time.Second

// Backend is a camera control backend a candidate can be used with.
type Backend string

const (
	BackendThingino Backend = "thingino"
	BackendONVIF    Backend = "onvif"
	BackendRTSP     Backend = "rtsp"
)

// Candidate is one device seen by at least one discovery source. The wizard
// chooses the backend (Thingino preferred when available) after probing it.
type Candidate struct {
	Backends []Backend `json:"backends"`

	// Name is the mDNS service instance or the ONVIF host when no friendly
	// name is advertised.
	Name string `json:"name,omitempty"`
	// Host is the address the wizard should probe. IPv4 is preferred, but an
	// IPv6 address may be the only one advertised.
	Host     string `json:"host"`
	Hostname string `json:"hostname,omitempty"`

	// Port is the HTTP/API port (Thingino and ONVIF). RTSPPort is kept
	// separately because a Thingino camera advertises both port 80 and 554.
	Port     int `json:"port,omitempty"`
	RTSPPort int `json:"rtsp_port,omitempty"`

	// Thingino mDNS TXT fields. Empty when the device didn't advertise them
	// (older firmware) or when the source is ONVIF/RTSP.
	Product  string `json:"product,omitempty"`
	Version  string `json:"version,omitempty"`
	Streamer string `json:"streamer,omitempty"`

	// ONVIF WS-Discovery fields.
	ONVIFXAddr  string   `json:"onvif_xaddr,omitempty"`
	ONVIFScopes []string `json:"onvif_scopes,omitempty"`
	ONVIFTypes  []string `json:"onvif_types,omitempty"`
}

// Result is what GET /api/discover returns. Warnings are non-fatal scanner
// failures (e.g. no multicast route) and must not hide the candidates that
// another source found.
type Result struct {
	Candidates []Candidate `json:"candidates"`
	Warnings   []string    `json:"warnings,omitempty"`
}

type scanResult struct {
	candidates []Candidate
	warnings   []string
}

// Discover runs the mDNS and WS-Discovery scans concurrently and merges the
// results. It never returns a fatal error: each scanner reports warnings, and
// an empty candidate list is a valid outcome.
func Discover(ctx context.Context) Result {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}

	ch := make(chan scanResult, 3)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		candidates, warnings := browseMDNS(ctx, "_thingino._tcp", BackendThingino)
		ch <- scanResult{candidates, warnings}
	}()
	go func() {
		defer wg.Done()
		candidates, warnings := browseMDNS(ctx, "_rtsp._tcp", BackendRTSP)
		ch <- scanResult{candidates, warnings}
	}()
	go func() {
		defer wg.Done()
		candidates, warnings := probeONVIF(ctx)
		ch <- scanResult{candidates, warnings}
	}()
	go func() {
		wg.Wait()
		close(ch)
	}()

	var all []Candidate
	var warnings []string
	for r := range ch {
		all = append(all, r.candidates...)
		warnings = append(warnings, r.warnings...)
	}
	return Result{Candidates: mergeCandidates(all), Warnings: dedupeStrings(warnings)}
}

// mergeCandidates folds multiple sightings of the same device into one entry.
// The key is the IP address when both sides have one; otherwise a matching
// hostname (".local" suffix ignored) is used. Merging by address is what makes
// a Thingino camera that also answers ONVIF show up as one candidate with
// backends ["thingino","onvif"].
func mergeCandidates(candidates []Candidate) []Candidate {
	out := make([]Candidate, 0, len(candidates))
	for _, c := range candidates {
		c.Host = normalizeHost(c.Host)
		c.Hostname = normalizeHost(c.Hostname)
		c.Name = strings.TrimSpace(c.Name)
		if c.Host == "" {
			c.Host = c.Hostname
		}
		if c.Name == "" {
			c.Name = c.Host
		}
		merged := false
		for i := range out {
			if sameDevice(out[i], c) {
				mergeInto(&out[i], c)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Host < out[j].Host
	})
	return out
}

func sameDevice(a, b Candidate) bool {
	if a.Host != "" && b.Host != "" && a.Host == b.Host {
		return true
	}
	if a.Hostname != "" && b.Hostname != "" && a.Hostname == b.Hostname {
		return true
	}
	if a.Host != "" && b.Hostname != "" && a.Host == b.Hostname {
		return true
	}
	if a.Hostname != "" && b.Host != "" && a.Hostname == b.Host {
		return true
	}
	return false
}

func mergeInto(dst *Candidate, src Candidate) {
	for _, b := range src.Backends {
		addBackend(dst, b)
	}
	fillString(&dst.Name, src.Name)
	fillString(&dst.Host, src.Host)
	fillString(&dst.Hostname, src.Hostname)
	fillString(&dst.Product, src.Product)
	fillString(&dst.Version, src.Version)
	fillString(&dst.Streamer, src.Streamer)
	fillString(&dst.ONVIFXAddr, src.ONVIFXAddr)
	if dst.Port == 0 {
		dst.Port = src.Port
	}
	if dst.RTSPPort == 0 {
		dst.RTSPPort = src.RTSPPort
	}
	if len(dst.ONVIFScopes) == 0 {
		dst.ONVIFScopes = src.ONVIFScopes
	}
	if len(dst.ONVIFTypes) == 0 {
		dst.ONVIFTypes = src.ONVIFTypes
	}
}

func fillString(dst *string, value string) {
	if *dst == "" {
		*dst = value
	}
}

func addBackend(c *Candidate, b Backend) {
	for _, existing := range c.Backends {
		if existing == b {
			return
		}
	}
	c.Backends = append(c.Backends, b)
	sort.Slice(c.Backends, func(i, j int) bool {
		return backendRank(c.Backends[i]) < backendRank(c.Backends[j])
	})
}

func backendRank(b Backend) int {
	switch b {
	case BackendThingino:
		return 0
	case BackendONVIF:
		return 1
	case BackendRTSP:
		return 2
	default:
		return 3
	}
}

func normalizeHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimSuffix(host, ".")
	host = strings.Trim(host, "[]")
	if i := strings.LastIndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	return host
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Route analysis: a site on a CDN can answer from several addresses, and the
// DNS that finds them all is not equally fast. Before a page is opened, probe
// the system DNS and two public ones, measure every candidate address, and keep
// the fastest; the app's own HTTP client then resolves through the fastest
// resolver and keeping the fastest result.

var routeResolvers = []struct{ Name, Server string }{
	{"系统", ""},
	{"阿里", "223.5.5.5:53"},
	{"腾讯", "119.29.29.29:53"},
}

type routeCandidate struct {
	Resolver string `json:"resolver"`
	IP       string `json:"ip"`
	DNSms    int64  `json:"dnsMs"`
	TTFBms   int64  `json:"ttfbMs"`
	Err      string `json:"err,omitempty"`
}

type webRouteInfo struct {
	Host          string           `json:"host"`
	Resolver      string           `json:"resolver"`
	IP            string           `json:"ip"`
	DNSms         int64            `json:"dnsMs"`
	TTFBms        int64            `json:"ttfbMs"`
	MobileLighter bool             `json:"mobileLighter,omitempty"`
	Candidates    []routeCandidate `json:"candidates,omitempty"`
	Updated       time.Time        `json:"updated"`
}

func dnsResolver(server string) *net.Resolver {
	if server == "" {
		return net.DefaultResolver
	}
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		return dialer.DialContext(ctx, "udp", server)
	}}
}

func lookupIPs(ctx context.Context, server, host string) ([]string, int64, error) {
	start := time.Now()
	addrs, err := dnsResolver(server).LookupIPAddr(ctx, host)
	if err != nil && server != "" {
		// Some networks drop plain UDP/53 but allow TCP.
		addrs, err = tcpDNSResolver(server).LookupIPAddr(ctx, host)
	}
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		return nil, elapsed, err
	}
	var ips []string
	for _, addr := range addrs {
		if addr.IP.To4() != nil {
			ips = append(ips, addr.IP.String())
		}
	}
	return ips, elapsed, nil
}

func tcpDNSResolver(server string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		return dialer.DialContext(ctx, "tcp", server)
	}}
}

// probeIP measures the time to the first byte of a response from one address.
func probeIP(ctx context.Context, host, ip string) (int64, error) {
	start := time.Now()
	dialer := net.Dialer{Timeout: 4 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip, "443"))
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	secure := tls.Client(conn, &tls.Config{ServerName: host, NextProtos: []string{"http/1.1"}})
	if err := secure.HandshakeContext(ctx); err != nil {
		return 0, err
	}
	fmt.Fprintf(secure, "GET / HTTP/1.1\r\nHost: %s\r\nUser-Agent: Mozilla/5.0\r\nAccept: */*\r\nConnection: close\r\n\r\n", host)
	if _, err := bufio.NewReader(secure).Peek(1); err != nil {
		return 0, err
	}
	return time.Since(start).Milliseconds(), nil
}

func analyzeRoute(ctx context.Context, host string) (webRouteInfo, error) {
	info := webRouteInfo{Host: host, Updated: time.Now()}
	seen := map[string]bool{}
	type resolverTime struct {
		name string
		ms   int64
	}
	var times []resolverTime
	for _, resolver := range routeResolvers {
		ips, dnsms, err := lookupIPs(ctx, resolver.Server, host)
		if err != nil {
			info.Candidates = append(info.Candidates, routeCandidate{Resolver: resolver.Name, DNSms: dnsms, Err: err.Error()})
			continue
		}
		times = append(times, resolverTime{resolver.Name, dnsms})
		for _, ip := range ips {
			if seen[ip] {
				continue
			}
			seen[ip] = true
			ttfb, probeErr := probeIP(ctx, host, ip)
			candidate := routeCandidate{Resolver: resolver.Name, IP: ip, DNSms: dnsms, TTFBms: ttfb}
			if probeErr != nil {
				candidate.Err = probeErr.Error()
			}
			info.Candidates = append(info.Candidates, candidate)
		}
	}
	sort.SliceStable(info.Candidates, func(i, j int) bool {
		a, b := info.Candidates[i], info.Candidates[j]
		if (a.Err == "") != (b.Err == "") {
			return a.Err == ""
		}
		if a.TTFBms != b.TTFBms {
			return a.TTFBms < b.TTFBms
		}
		return a.DNSms < b.DNSms
	})
	for _, candidate := range info.Candidates {
		if candidate.Err == "" && candidate.IP != "" {
			info.IP, info.TTFBms = candidate.IP, candidate.TTFBms
			break
		}
	}
	// The line in the page names the resolver that answered fastest.
	for _, t := range times {
		if info.Resolver == "" || t.ms < info.DNSms {
			info.Resolver, info.DNSms = t.name, t.ms
		}
	}
	if info.IP == "" {
		return info, fmt.Errorf("没有可用线路")
	}
	return info, nil
}

// routeStore keeps the analysed routes in the app data folder.
type routeStore struct {
	mu     sync.Mutex
	path   string
	routes map[string]webRouteInfo
}

func newRouteStore(path string) *routeStore {
	return &routeStore{path: path, routes: map[string]webRouteInfo{}}
}

func (s *routeStore) load() {
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var list []webRouteInfo
	if json.Unmarshal(data, &list) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, info := range list {
		s.routes[info.Host] = info
	}
}

func (s *routeStore) save() {
	if s.path == "" {
		return
	}
	s.mu.Lock()
	list := make([]webRouteInfo, 0, len(s.routes))
	for _, info := range s.routes {
		list = append(list, info)
	}
	s.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Host < list[j].Host })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.path, data, 0o600)
}

func (s *routeStore) get(host string) (webRouteInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, ok := s.routes[host]
	return info, ok
}

func (s *routeStore) put(info webRouteInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[info.Host] = info
}

func routeStorePath() string {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(sourcePath), "web-routes.json")
}

package iptv

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zhangping/internal/httpx"
)

const (
	// A burst of a few hundred KB says nothing about a relay that starts fast
	// and then throttles, so sample a slice big enough to expose the sustained
	// rate of a 3–4 Mbps live line.
	probeSampleBytes = 1500 << 10
	probeListBytes   = 64 << 10
	probeTimeout     = 9 * time.Second
)

// ProbeSpeed estimates how fast a live stream URL delivers data, in KB/s.
//
// For an HLS playlist it measures the newest segment (the first one live
// playback reads), because relays serve fresh segments fast and expired ones
// very slowly. For other HTTP streams it measures the head of the stream.
func ProbeSpeed(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (float64, error) {
	if client == nil {
		client = httpx.NewClient(probeTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	target, playlist := probeTarget(ctx, client, rawURL, headers)
	if target == "" {
		return 0, fmt.Errorf("线路地址无效")
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Zhangping/1.0")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("线路返回 %d", resp.StatusCode)
	}
	limit := int64(probeSampleBytes)
	if playlist {
		limit = 1 << 10 // a playlist only needs its headers, not the body
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, limit))
	elapsed := time.Since(start).Seconds()
	if n <= 0 {
		if err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("线路无响应")
	}
	if elapsed <= 0 {
		elapsed = 0.001
	}
	return float64(n) / 1024 / elapsed, nil
}

// probeTarget resolves rawURL to the byte range worth timing: the newest media
// segment of an HLS playlist (following one master playlist level), or rawURL
// itself for plain streams. playlist reports whether the target is a tiny
// playlist file rather than media data.
func probeTarget(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (string, bool) {
	body, err := fetchSmall(ctx, client, rawURL, headers, probeListBytes)
	if err != nil || !strings.HasPrefix(strings.TrimSpace(body), "#EXTM3U") {
		// Not a playlist (or unreadable): time the URL itself.
		return rawURL, false
	}
	uri := lastPlaylistURI(body)
	if uri == "" {
		return rawURL, true
	}
	next := resolveURI(rawURL, uri)
	if strings.Contains(body, "#EXT-X-STREAM-INF") {
		// Master playlist: one more level down to the variant's segments.
		if inner, err := fetchSmall(ctx, client, next, headers, probeListBytes); err == nil {
			if seg := lastPlaylistURI(inner); seg != "" {
				return resolveURI(next, seg), false
			}
		}
		return next, true
	}
	return next, false
}

// lastPlaylistURI returns the last non-comment, non-empty line, which for a live
// playlist is the newest segment.
func lastPlaylistURI(body string) string {
	lines := strings.Split(body, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return line
	}
	return ""
}

func resolveURI(base, ref string) string {
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return ref
	}
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

func fetchSmall(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, limit int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Zhangping/1.0")
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

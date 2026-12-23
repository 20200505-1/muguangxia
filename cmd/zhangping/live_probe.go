package main

import (
	"context"
	"time"

	"zhangping/internal/iptv"
)

// liveSpeedTTL is how long a measured stream speed stays usable. Relays change
// by the hour, so a stale ranking is worse than none.
const liveSpeedTTL = 10 * time.Minute

// liveUsableKBps is the throughput below which a line cannot carry even a low
// bitrate live channel, so starting on it just burns the first seconds on a
// stall. It is a floor, not a ranking rule: swapping a working line for a
// slightly faster one costs a restart and gains little.
const liveUsableKBps = 200

// liveSpeed is one measured stream.
type liveSpeed struct {
	kbps float64
	at   time.Time
}

// probeLiveStreams measures every stream of one channel in the background so the
// next play of that channel starts on the fastest one. Relays differ a lot: a
// fresh segment comes back in 200ms while the same CDN takes 20s for an older
// one, so picking the wrong line shows up as a stall instead of a slow start.
func (a *app) probeLiveStreams(index int) {
	if a.live.probeOff {
		return
	}
	if index < 0 || index >= len(a.live.channels) {
		return
	}
	channel := a.live.channels[index]
	if len(channel.Streams) < 2 {
		return
	}
	now := a.liveNow()
	pending := make([]int, 0, len(channel.Streams))
	for i, stream := range channel.Streams {
		if cached, ok := a.live.streamSpeed[stream.URL]; ok && now.Sub(cached.at) < liveSpeedTTL {
			continue
		}
		pending = append(pending, i)
	}
	if len(pending) == 0 || a.running(jobLiveProbe) {
		return
	}
	streams := channel.Streams
	client := a.live.epgClient
	a.run(jobLiveProbe, "", func(ctx context.Context) (jobResult, error) {
		// Lines are measured in parallel: a dead or throttled relay spends the
		// whole timeout, and measuring them one by one would take that long
		// times the number of lines.
		type result struct {
			url  string
			kbps float64
		}
		results := make(chan result, len(pending))
		for _, i := range pending {
			go func(stream iptv.Stream) {
				kbps, err := iptv.ProbeSpeed(ctx, client, stream.URL, stream.Headers)
				if err != nil {
					results <- result{url: stream.URL}
					return
				}
				results <- result{url: stream.URL, kbps: kbps}
			}(streams[i])
		}
		measured := make(map[string]liveSpeed, len(pending))
		for range pending {
			// A zero speed records "measured and unusable" so the next play can
			// skip a dead relay instead of timing out on it again.
			if r := <-results; r.url != "" {
				measured[r.url] = liveSpeed{kbps: r.kbps, at: time.Now()}
			}
		}
		if len(measured) == 0 {
			return jobResult{}, nil
		}
		return jobResult{apply: func() {
			if a.live.streamSpeed == nil {
				a.live.streamSpeed = map[string]liveSpeed{}
			}
			for u, s := range measured {
				a.live.streamSpeed[u] = s
			}
		}}, nil
	}, func(error) {})
}

// liveStreamPick 选「点开先播哪条线路」。画质优先：量到宽高且连得上的线路里
// 取分辨率最高的，同画质取延时短的——同一个台常有一条 480P 和一条 1080P，
// 数组顺序和画质没关系，不能因为第一条能用就播它。
// 全都没量出画质时退回旧口径：跳过实测打不开或太慢的线路，按顺序取第一条。
func (a *app) liveStreamPick(index int) int {
	if index < 0 || index >= len(a.live.channels) {
		return 0
	}
	streams := a.live.channels[index].Streams
	if len(streams) < 2 {
		return 0
	}
	now := a.liveNow()
	best, bestPixels, bestMs := -1, 0, int64(0)
	for i, stream := range streams {
		if a.liveLineDead(stream.URL, now) {
			continue
		}
		entry, asked := a.liveQuality.lookup(stream.URL, now)
		if !asked || !entry.Reach || entry.Width <= 0 || entry.Height <= 0 {
			continue
		}
		pixels := entry.Width * entry.Height
		if best < 0 || pixels > bestPixels || (pixels == bestPixels && entry.Ms > 0 && (bestMs == 0 || entry.Ms < bestMs)) {
			best, bestPixels, bestMs = i, pixels, entry.Ms
		}
	}
	if best >= 0 {
		return best
	}
	for i, stream := range streams {
		if a.liveLineDead(stream.URL, now) {
			continue
		}
		s, measured := a.live.streamSpeed[stream.URL]
		if !measured || now.Sub(s.at) > liveSpeedTTL {
			return i
		}
		if s.kbps >= liveUsableKBps {
			return i
		}
	}
	return 0
}

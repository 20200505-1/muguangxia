// Package m3u8clean removes inserted advertising segments from HLS media
// playlists before they reach the player.
//
// The cleaner never decodes video. It works on the playlist only and is
// deliberately conservative: every removal has to survive a strict playlist
// validation and a removal-budget check, otherwise the original playlist is
// returned untouched.
package m3u8clean

import (
	"math"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Result is the cleaned playlist and the number of removed media segments.
// Changed is false when the original playlist is returned byte-for-byte
// (after line-ending normalisation only).
type Result struct {
	Playlist string
	Removed  int
	Changed  bool
}

const (
	maxCueBlockSegments = 12
	maxHeuristicBlock   = 12
	maxAbnormalRun      = 8
	maxRemovalRatio     = 0.35
)

var (
	adURIPattern = regexp.MustCompile(`(?i)(^|[/?&=_.-])(ads?|adv|advert(?:ise(?:ment)?)?|commercial|preroll|pre-roll|midroll|mid-roll|postroll|post-roll|sponsor|scte|vast|vmap|interstitial|bumper)([/?&=_.-]|$)`)
	digitsRun    = regexp.MustCompile(`\d+`)
)

var adDomainKeywords = []string{
	"doubleclick", "googlesyndication", "googlevideo-ads", "adsystem",
	"adservice", "adserver", "adnxs", "criteo", "taboola", "outbrain",
	"moatads", "scorecardresearch", "quantserve", "adsterra",
	"propellerads", "popads", "exoclick", "juicyads", "trafficjunky",
	"adcash", "clickadu", "hilltopads", "vidoomy", "aniview",
	"springserve", "spotxchange", "teads", "smartadserver", "adform",
	"pubmatic", "rubiconproject", "amazon-adsystem", "adcolony",
	"unityads", "vungle", "applovin", "inmobi", "advertising",
}

type segment struct {
	tags       []string
	uri        string
	abs        string
	dur        float64
	durOK      bool
	precision  int // -1 when there is no usable EXTINF
	frameRate  int // 24, 25, 30, or 0 when ambiguous/unknown
	group      int
	host       string
	dir        string
	family     string
	adURI      bool
	adDomain   bool
	adTag      bool
	cueBreak   bool
	drop       bool
	reasonBits uint8
}

type groupStats struct {
	idxs        []int
	dur         float64
	host        string
	dir         string
	family      string
	adLikeCount int
}

// Clean removes obvious inserted ad segments from a media playlist. Non-media
// playlists (master playlists) and malformed playlists are returned unchanged.
func Clean(playlistURL, content string) Result {
	original := strings.TrimPrefix(content, "\ufeff")
	if strings.HasPrefix(original, "#EXTM3U") == false {
		return Result{Playlist: content}
	}
	original = strings.ReplaceAll(original, "\r\n", "\n")
	original = strings.ReplaceAll(original, "\r", "\n")

	header, segments, trailer, ok := parsePlaylist(playlistURL, original)
	if !ok || len(segments) == 0 {
		return Result{Playlist: content}
	}
	if hasMasterPlaylistTag(original) || len(segments) < 2 {
		return Result{Playlist: content}
	}

	annotate(segments)
	totalSegments := len(segments)
	totalDuration := 0.0
	for i := range segments {
		totalDuration += segments[i].dur
	}
	isVOD := strings.Contains(original, "#EXT-X-ENDLIST")

	removed := 0
	removedDuration := 0.0
	canDrop := func(idxs []int, maxRatio float64) bool {
		if len(idxs) == 0 {
			return false
		}
		if totalSegments-(removed+len(idxs)) < 2 {
			return false
		}
		if float64(removed+len(idxs)) > float64(totalSegments)*maxRatio {
			return false
		}
		dur := 0.0
		for _, i := range idxs {
			dur += segments[i].dur
		}
		if isVOD && totalDuration > 1 && removedDuration+dur > totalDuration*maxRatio {
			return false
		}
		return true
	}
	applyDrop := func(idxs []int) {
		for _, i := range idxs {
			if segments[i].drop {
				continue
			}
			segments[i].drop = true
			removed++
			removedDuration += segments[i].dur
		}
	}

	// 1. Bounded CUE-OUT / CUE-IN ad breaks are the most explicit signal.
	for i := 0; i < len(segments); {
		if !segments[i].cueBreak || segments[i].drop {
			i++
			continue
		}
		j := i
		for j < len(segments) && segments[j].cueBreak && !segments[j].drop {
			j++
		}
		idxs := indexRange(i, j)
		if len(idxs) <= maxCueBlockSegments && canDrop(idxs, 0.35) {
			applyDrop(idxs)
		}
		i = j
	}

	// 2. Segments whose URL/path carries an unambiguous ad keyword or ad host.
	// This is treated as one all-or-nothing batch: a CDN whose whole path is
	// accidentally named "ad" must not lose 30% of its playlist.
	var strong []int
	for i := range segments {
		if !segments[i].drop && (segments[i].adURI || segments[i].adDomain) {
			strong = append(strong, i)
		}
	}
	if canDrop(strong, 0.30) {
		applyDrop(strong)
	}

	if isVOD && totalSegments >= 4 {
		applyVODHeuristics(segments, totalDuration, applyDrop, canDrop)
	}

	if removed == 0 {
		return Result{Playlist: content}
	}
	// Final safety net independent of the staged budgets.
	if removed > totalSegments || totalSegments-removed < 2 || float64(removed) > float64(totalSegments)*maxRemovalRatio {
		return Result{Playlist: content}
	}
	if isVOD && totalDuration > 1 && removedDuration > totalDuration*maxRemovalRatio {
		return Result{Playlist: content}
	}

	out := rebuildPlaylist(header, segments, trailer)
	if out == "" || !validatePlaylist(out, totalSegments-removed) {
		return Result{Playlist: content}
	}
	return Result{Playlist: out, Removed: removed, Changed: true}
}

func parsePlaylist(base, content string) (header []string, segments []*segment, trailer []string, ok bool) {
	lines := strings.Split(content, "\n")
	seenURI := false
	var pending []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if !seenURI && isPlaylistHeaderTag(line) {
				header = append(header, line)
				continue
			}
			if !seenURI {
				pending = append(pending, line)
				continue
			}
			pending = append(pending, line)
			continue
		}
		abs := resolveURL(base, line)
		seg := &segment{tags: append([]string(nil), pending...), uri: line, abs: abs}
		if len(segments) > 0 {
			seg.group = segments[len(segments)-1].group
		}
		parseSegment(seg)
		segments = append(segments, seg)
		pending = pending[:0]
		seenURI = true
	}
	trailer = append(trailer, pending...)
	return header, segments, trailer, true
}

func isPlaylistHeaderTag(line string) bool {
	switch {
	case line == "#EXTM3U",
		strings.HasPrefix(line, "#EXT-X-VERSION:"),
		strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"),
		strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"),
		strings.HasPrefix(line, "#EXT-X-DISCONTINUITY-SEQUENCE:"),
		strings.HasPrefix(line, "#EXT-X-PLAYLIST-TYPE:"),
		strings.HasPrefix(line, "#EXT-X-START:"),
		strings.HasPrefix(line, "#EXT-X-INDEPENDENT-SEGMENTS"),
		strings.HasPrefix(line, "#EXT-X-ALLOW-CACHE:"):
		return true
	}
	return false
}

func hasMasterPlaylistTag(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#EXT-X-STREAM-INF:") || strings.HasPrefix(t, "#EXT-X-I-FRAME-STREAM-INF:") {
			return true
		}
	}
	return false
}

func parseSegment(seg *segment) {
	seg.precision = -1
	for _, tag := range seg.tags {
		if isDiscontinuity(tag) {
			seg.group++
		}
		if strings.HasPrefix(tag, "#EXTINF:") {
			value := strings.TrimPrefix(tag, "#EXTINF:")
			if c := strings.IndexByte(value, ','); c >= 0 {
				value = value[:c]
			}
			value = strings.TrimSpace(value)
			if value != "" {
				if d, err := strconv.ParseFloat(value, 64); err == nil && d >= 0 && !math.IsNaN(d) && !math.IsInf(d, 0) {
					seg.dur = d
					seg.durOK = true
				}
				seg.precision = decimalPrecision(value)
			}
		}
		if isAdSignalTag(tag) || isAdDateRange(tag) {
			seg.adTag = true
		}
	}
	u, err := url.Parse(seg.abs)
	if err == nil && u.Host != "" {
		seg.host = strings.ToLower(u.Host)
		dir := path.Dir(u.Path)
		if dir == "." {
			dir = ""
		}
		seg.dir = seg.host + dir
		seg.family = seg.host + "|" + dir + "|" + wildcardName(path.Base(u.Path))
	}
	pathQuery := ""
	if u != nil {
		pathQuery = u.EscapedPath()
		if u.RawQuery != "" {
			pathQuery += "?" + u.RawQuery
		}
	}
	seg.adURI = pathQuery != "" && adURIPattern.MatchString(pathQuery)
	seg.adDomain = isAdHost(seg.host)
}

func isDiscontinuity(tag string) bool {
	return strings.HasPrefix(tag, "#EXT-X-DISCONTINUITY") && !strings.HasPrefix(tag, "#EXT-X-DISCONTINUITY-SEQUENCE")
}

func isCueOut(tag string) bool {
	return strings.HasPrefix(tag, "#EXT-X-CUE-OUT") && !strings.HasPrefix(tag, "#EXT-X-CUE-OUT-CONT")
}

func isAdSignalTag(tag string) bool {
	switch {
	case strings.HasPrefix(tag, "#EXT-OATCLS-SCTE35"),
		strings.HasPrefix(tag, "#EXT-X-SCTE35"),
		strings.HasPrefix(tag, "#EXT-X-SPLICEPOINT-SCTE35"),
		strings.HasPrefix(tag, "#EXT-X-ASSET"),
		strings.HasPrefix(tag, "#EXT-X-VMAP-AD-BREAK"),
		strings.HasPrefix(tag, "#EXT-X-AD"):
		return true
	}
	return false
}

func isAdDateRange(tag string) bool {
	if !strings.HasPrefix(tag, "#EXT-X-DATERANGE") {
		return false
	}
	lower := strings.ToLower(tag)
	return strings.Contains(lower, "x-asset-uri") || strings.Contains(lower, "x-asset-list") ||
		strings.Contains(lower, "scte") || strings.Contains(lower, "cue") ||
		strings.Contains(lower, "interstitial") || strings.Contains(lower, "vmap") ||
		strings.Contains(lower, "vast") || strings.Contains(lower, "advert") ||
		strings.Contains(lower, "commercial") || strings.Contains(lower, "preroll") ||
		strings.Contains(lower, "midroll") || strings.Contains(lower, "postroll") ||
		strings.Contains(lower, "bumper")
}

func isAdHost(host string) bool {
	lower := strings.ToLower(host)
	if lower == "" {
		return false
	}
	for _, kw := range adDomainKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	for _, label := range strings.Split(lower, ".") {
		switch label {
		case "ad", "ads", "adv", "advert", "adservice", "adserver":
			return true
		}
	}
	return false
}

func resolveURL(base, raw string) string {
	r, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if r.IsAbs() {
		return r.String()
	}
	b, err := url.Parse(base)
	if err != nil || b == nil {
		return raw
	}
	return b.ResolveReference(r).String()
}

func wildcardName(name string) string {
	return digitsRun.ReplaceAllString(name, "#")
}

func decimalPrecision(value string) int {
	if dot := strings.IndexByte(value, '.'); dot >= 0 {
		end := len(value)
		if e := strings.IndexAny(value, "eE"); e >= 0 {
			end = e
		}
		if end > dot+1 {
			return end - dot - 1
		}
		return 0
	}
	return 0
}

func annotate(segments []*segment) {
	inCue := false
	for _, seg := range segments {
		for _, tag := range seg.tags {
			if strings.HasPrefix(tag, "#EXT-X-CUE-IN") {
				inCue = false
			}
		}
		if inCue {
			seg.cueBreak = true
		}
		for _, tag := range seg.tags {
			if isCueOut(tag) {
				inCue = true
				seg.cueBreak = true
			}
		}
		seg.frameRate = classifyFrameRate(seg)
	}
}

func classifyFrameRate(seg *segment) int {
	if !seg.durOK || seg.dur <= 0 {
		return 0
	}
	rates := []struct {
		name int
		fps  float64
	}{
		{24, 23.976}, {24, 24}, {25, 25}, {30, 29.97}, {30, 30},
	}
	matched := map[int]bool{}
	for _, r := range rates {
		n := seg.dur * r.fps
		if math.Abs(n-math.Round(n)) < 0.035 {
			matched[r.name] = true
		}
	}
	if len(matched) != 1 {
		return 0
	}
	for name := range matched {
		return name
	}
	return 0
}

func indexRange(a, b int) []int {
	out := make([]int, 0, b-a)
	for i := a; i < b; i++ {
		out = append(out, i)
	}
	return out
}

type dropFunc func([]int)
type canDropFunc func([]int, float64) bool

func applyVODHeuristics(segments []*segment, totalDuration float64, applyDrop dropFunc, canDrop canDropFunc) {
	// Dominant EXTINF precision and frame-rate signature across the playlist.
	precisionCounts := map[int]int{}
	frameCounts := map[int]int{}
	precisionTotal := 0
	for _, seg := range segments {
		if seg.drop {
			continue
		}
		if seg.precision >= 0 {
			precisionCounts[seg.precision]++
			precisionTotal++
		}
		if seg.frameRate != 0 {
			frameCounts[seg.frameRate]++
		}
	}
	majorPrecision := -1
	if precisionTotal >= 8 {
		best := 0
		for p, n := range precisionCounts {
			if n > best {
				best, majorPrecision = n, p
			}
		}
		if majorPrecision >= 0 && float64(best) < float64(precisionTotal)*0.70 {
			majorPrecision = -1
		}
	}
	majorFrame := dominantFrameRate(frameCounts, len(segments))
	anomaly := func(seg *segment) bool {
		precBad := majorPrecision >= 0 && seg.precision >= 0 && seg.precision != majorPrecision
		frameBad := majorFrame != 0 && seg.frameRate != 0 && seg.frameRate != majorFrame
		return precBad || frameBad
	}

	stats := buildGroups(segments)
	if len(stats) >= 2 {
		main := pickMainGroup(stats)
		if main != nil && len(main.idxs) >= 3 {
			// Dominant host/dir/family from the main content group.
			mainHost := modeHost(segments, main.idxs)
			mainDir := modeDir(segments, main.idxs)
			mainFamily := modeFamily(segments, main.idxs)
			var candidates []int
			lastGroup := segments[len(segments)-1].group
			for _, g := range stats {
				if g == main || len(g.idxs) == 0 {
					continue
				}
				if segments[g.idxs[0]].group == lastGroup {
					continue // never cut a trailing block by heuristic alone
				}
				count := len(g.idxs)
				short := count <= maxHeuristicBlock && (count <= 2 || g.dur < main.dur*0.35) && g.dur <= 180
				if !short {
					continue
				}
				hostDiff := g.host != "" && mainHost != "" && g.host != mainHost
				dirDiff := g.dir != "" && mainDir != "" && g.dir != mainDir
				famDiff := g.family != "" && mainFamily != "" && g.family != mainFamily
				anomalyCount := 0
				for _, idx := range g.idxs {
					if anomaly(segments[idx]) {
						anomalyCount++
					}
				}
				anom := anomalyCount > 0 && anomalyCount*2 >= count
				adLike := g.adLikeCount > 0
				score := 0
				if adLike {
					score += 3
				}
				if hostDiff {
					score += 2
				}
				if dirDiff {
					score += 1
				}
				if famDiff {
					score += 2
				}
				if anom {
					score += 2
				}
				if score >= 3 && (adLike || hostDiff || anom) {
					candidates = append(candidates, g.idxs...)
				}
			}
			if len(candidates) > 0 && canDrop(candidates, 0.35) {
				applyDrop(candidates)
			}
		}
	}

	// Run-based check catches inserted ad segments that have no discontinuity
	// tag: a short consecutive run outside the dominant URL family, backed by
	// at least one strong signal.
	mainFamily, share := dominantFamily(segments)
	if mainFamily != "" && share >= 0.60 {
		mainHost, mainDir := familyHostDir(segments, mainFamily)
		var candidates []int
		for i := 0; i < len(segments); {
			if segments[i].drop || segments[i].family == mainFamily {
				i++
				continue
			}
			j := i
			for j < len(segments) && !segments[j].drop && segments[j].family != mainFamily {
				j++
			}
			run := indexRange(i, j)
			runDur := 0.0
			adLike, hostDiff, dirDiff, anom := false, false, false, false
			for _, idx := range run {
				seg := segments[idx]
				runDur += seg.dur
				if seg.adURI || seg.adDomain || seg.adTag || seg.cueBreak {
					adLike = true
				}
				if seg.host != "" && mainHost != "" && seg.host != mainHost {
					hostDiff = true
				}
				if seg.dir != "" && mainDir != "" && seg.dir != mainDir {
					dirDiff = true
				}
				if anomaly(seg) {
					anom = true
				}
			}
			if len(run) <= maxAbnormalRun && runDur <= 120 && runDur <= totalDuration*0.15 {
				score := 0
				if adLike {
					score += 3
				}
				if hostDiff {
					score += 2
				}
				if dirDiff {
					score += 1
				}
				if anom {
					score += 2
				}
				if score >= 3 && (adLike || hostDiff || anom) {
					candidates = append(candidates, run...)
				}
			}
			i = j
		}
		if len(candidates) > 0 && canDrop(candidates, 0.25) {
			applyDrop(candidates)
		}
	}
}

func dominantFrameRate(counts map[int]int, totalSegments int) int {
	bestName, best := 0, 0
	tie := false
	for name, n := range counts {
		switch {
		case n > best:
			bestName, best, tie = name, n, false
		case n == best && n > 0:
			tie = true
		}
	}
	// A frame-rate signature must belong to the bulk of the playlist; a short
	// inserted block with its own cadence must never become the "dominant"
	// cadence and make the real content look anomalous.
	if best < 4 || tie || best*2 < totalSegments {
		return 0
	}
	return bestName
}

func buildGroups(segments []*segment) []*groupStats {
	byGroup := map[int]*groupStats{}
	var order []int
	for i, seg := range segments {
		if seg.drop {
			continue
		}
		g := byGroup[seg.group]
		if g == nil {
			g = &groupStats{}
			byGroup[seg.group] = g
			order = append(order, seg.group)
		}
		g.idxs = append(g.idxs, i)
		g.dur += seg.dur
		if seg.adURI || seg.adDomain || seg.adTag || seg.cueBreak {
			g.adLikeCount++
		}
	}
	out := make([]*groupStats, 0, len(order))
	for _, id := range order {
		g := byGroup[id]
		g.host = modeHost(segments, g.idxs)
		g.dir = modeDir(segments, g.idxs)
		g.family = modeFamily(segments, g.idxs)
		out = append(out, g)
	}
	return out
}

func pickMainGroup(stats []*groupStats) *groupStats {
	var main *groupStats
	for _, g := range stats {
		if len(g.idxs) == 0 {
			continue
		}
		if main == nil || g.dur > main.dur || (g.dur == main.dur && len(g.idxs) > len(main.idxs)) {
			main = g
		}
	}
	return main
}

func modeHost(segments []*segment, idxs []int) string {
	counts := map[string]int{}
	for _, i := range idxs {
		if h := segments[i].host; h != "" {
			counts[h]++
		}
	}
	return modeOf(counts)
}

func modeDir(segments []*segment, idxs []int) string {
	counts := map[string]int{}
	for _, i := range idxs {
		if d := segments[i].dir; d != "" {
			counts[d]++
		}
	}
	return modeOf(counts)
}

func modeFamily(segments []*segment, idxs []int) string {
	counts := map[string]int{}
	for _, i := range idxs {
		if f := segments[i].family; f != "" {
			counts[f]++
		}
	}
	return modeOf(counts)
}

func modeOf(counts map[string]int) string {
	best, n := "", 0
	for k, c := range counts {
		if c > n || (c == n && k < best) {
			best, n = k, c
		}
	}
	return best
}

func dominantFamily(segments []*segment) (string, float64) {
	counts := map[string]int{}
	total := 0
	for _, seg := range segments {
		if seg.drop || seg.family == "" {
			continue
		}
		counts[seg.family]++
		total++
	}
	if total == 0 {
		return "", 0
	}
	best, n := modeOf(counts), 0
	for _, c := range counts {
		if c > n {
			n = c
		}
	}
	return best, float64(n) / float64(total)
}

func familyHostDir(segments []*segment, family string) (string, string) {
	for _, seg := range segments {
		if seg.family == family {
			return seg.host, seg.dir
		}
	}
	return "", ""
}

func rebuildPlaylist(header []string, segments []*segment, trailer []string) string {
	var b strings.Builder
	leadingDropped := 0
	for leadingDropped < len(segments) && segments[leadingDropped].drop {
		leadingDropped++
	}
	for _, line := range header {
		if strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:") && leadingDropped > 0 {
			if seq, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"))); err == nil {
				line = "#EXT-X-MEDIA-SEQUENCE:" + strconv.Itoa(seq+leadingDropped)
			}
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	emitted := false
	hadDrop := false
	for _, seg := range segments {
		if seg.drop {
			hadDrop = true
			continue
		}
		if hadDrop && emitted && !hasDiscontinuity(seg.tags) {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		for _, tag := range seg.tags {
			if tag == "#EXT-X-AD" || strings.HasPrefix(tag, "#EXT-X-AD:") ||
				strings.HasPrefix(tag, "#EXT-X-AD-BREAK") || strings.HasPrefix(tag, "#EXT-X-VMAP-AD-BREAK") {
				continue
			}
			if isAdDateRange(tag) {
				continue
			}
			b.WriteString(tag)
			b.WriteByte('\n')
		}
		b.WriteString(seg.uri)
		b.WriteByte('\n')
		emitted = true
	}
	for _, line := range trailer {
		if isAdDateRange(line) || strings.HasPrefix(line, "#EXT-X-AD") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func hasDiscontinuity(tags []string) bool {
	for _, tag := range tags {
		if isDiscontinuity(tag) {
			return true
		}
	}
	return false
}

func validatePlaylist(content string, wantSegments int) bool {
	if !strings.HasPrefix(strings.TrimSpace(content), "#EXTM3U") {
		return false
	}
	count := 0
	pendingExtInf := false
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "#EXTINF:") {
				if pendingExtInf {
					return false
				}
				pendingExtInf = true
			}
			continue
		}
		count++
		pendingExtInf = false
	}
	return !pendingExtInf && count == wantSegments && count >= 2
}
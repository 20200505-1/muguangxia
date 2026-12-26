package main

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// resolutionKnownRank is the lowest picture rank that states a resolution. The
// tags below it — TC 枪版, HD, BD — say nothing about how many lines the stream
// actually has, so a card showing only one of those still gets probed.
const resolutionKnownRank = 4 // 720P

// cardSignal is what a search result says about a title before it is opened:
// the best picture its sources can prove, the fastest measured response among
// those sources, and how the two add up as a recommendation dot.
//
// The picture comes from the source's own vod_remarks when it states one, and
// otherwise from a probe of the stream itself (see quality_cache.go): a card
// shows a size only when that size was actually seen, never a guess.
type cardSignal struct {
	quality     string        // "1080P", "4K", "HD"… empty when nothing states one
	qualityRank int           // 0=unknown, else distinct aggQualities rank (TC lowest, 4K highest)
	latency     time.Duration // fastest known source response
	hasLatency  bool
	level       cardLevel

	// episodeCount is the largest episode count any source states, and
	// episodesComplete is true when a source calls the run finished ("全36集").
	episodeCount     int
	episodesComplete bool
}

// episodes is the card's episode label: "全36集" when a source says the run is
// complete, otherwise "更新至12集"; empty when no source states a count.
func (s cardSignal) episodes() string {
	switch {
	case s.episodeCount <= 0:
		return ""
	case s.episodesComplete:
		return "全" + strconv.Itoa(s.episodeCount) + "集"
	default:
		return "更新至" + strconv.Itoa(s.episodeCount) + "集"
	}
}

type cardLevel int

const (
	cardLevelNone cardLevel = iota
	cardLevelGood
	cardLevelFair
	cardLevelPoor
)

// shown reports whether the card has anything worth drawing.
func (s cardSignal) shown() bool {
	return s.quality != "" || s.hasLatency
}

// text is the pill's copy: "1080P · 169ms", or whichever half is known.
func (s cardSignal) text() string {
	switch {
	case s.quality != "" && s.hasLatency:
		return s.quality + " · " + formatLatency(s.latency)
	case s.quality != "":
		return s.quality
	case s.hasLatency:
		return formatLatency(s.latency)
	}
	return ""
}

// label describes the signal for screen readers and the card tooltip.
func (s cardSignal) label() string {
	var parts []string
	if s.quality != "" {
		parts = append(parts, "画质 "+s.quality)
	}
	if s.hasLatency {
		parts = append(parts, "响应 "+formatLatency(s.latency))
	}
	switch s.level {
	case cardLevelGood:
		parts = append(parts, "推荐")
	case cardLevelFair:
		parts = append(parts, "一般")
	case cardLevelPoor:
		parts = append(parts, "较慢")
	}
	return strings.Join(parts, "，")
}

// searchCardSignal folds one result group's sources into a single signal:
// the best picture label wins, and the fastest source answers for latency.
func (a *app) searchCardSignal(group titleGroup) cardSignal {
	var s cardSignal
	for _, item := range group.items {
		if label, rank := qualityFromRemarks(item.Video.Remarks); rank > s.qualityRank {
			s.quality, s.qualityRank = label, rank
		}
		// A measured size beats an advertised one: it is what the player will
		// actually open when the card is clicked.
		if measured, ok := a.quality.get(qualityKey(item)); ok {
			if rank := qualityRankForLabel(measured.Label); rank > s.qualityRank {
				s.quality, s.qualityRank = measured.Label, rank
			}
		}
		if d, ok := a.latency.get(item.Entry.Key()); ok && (!s.hasLatency || d < s.latency) {
			s.latency, s.hasLatency = d, true
		}
		// A later source may know more episodes than the first one, and a
		// "全36集" beats an "更新至12集" even when the number is smaller.
		if n, complete := episodesFromRemarks(item.Video.Remarks); n > 0 {
			if n > s.episodeCount || complete && !s.episodesComplete {
				s.episodeCount, s.episodesComplete = n, complete
			}
		}
	}
	s.level = signalLevel(s.qualityRank, s.latency, s.hasLatency)
	return s
}

// epCompleteRe matches a finished run: "全36集", "共24集", "36集全".
var epCompleteRe = regexp.MustCompile(`(?:全|共)\s*(\d{1,4})\s*集|(\d{1,4})\s*集\s*全`)

// epUpdateRe matches an ongoing run: "更新至12集", "更新至第12集", "更至12集".
var epUpdateRe = regexp.MustCompile(`(?:更新至|更至|更新)\s*第?\s*(\d{1,4})\s*集`)

// episodesFromRemarks reads an episode count out of the source's remark text.
// Sites phrase it either way round ("全36集" / "更新至12集"), and both are
// worth showing; what must not happen is reading "更新至1080集" as a picture
// size (qualityFromRemarks strips those) or a year as a count.
func episodesFromRemarks(remarks string) (int, bool) {
	if m := epCompleteRe.FindStringSubmatch(remarks); m != nil {
		for _, group := range m[1:] {
			if n, err := strconv.Atoi(group); err == nil && n > 0 {
				return n, true
			}
		}
	}
	if m := epUpdateRe.FindStringSubmatch(remarks); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n, false
		}
	}
	return 0, false
}

// signalLevel turns the measured response and the advertised picture into the
// dot. A screener print is red whatever its speed; fast and at least 720P is a
// recommendation, as is a very quick answer from any source; anything slower
// than two seconds reads red; the rest — including a site never measured —
// sits in the middle.
func signalLevel(qualityRank int, latency time.Duration, hasLatency bool) cardLevel {
	if qualityRank == 1 { // TC 枪版
		return cardLevelPoor
	}
	if hasLatency {
		if latency > 2*time.Second {
			return cardLevelPoor
		}
		if latency <= 400*time.Millisecond || latency <= 800*time.Millisecond && qualityRank >= 4 {
			return cardLevelGood
		}
		return cardLevelFair
	}
	if qualityRank >= 5 { // advertised 1080P or better
		return cardLevelGood
	}
	return cardLevelFair
}

// cardSignalRow draws the dot plus its copy on a result card: green means the
// title is worth opening now, yellow is the unremarkable middle, red is a
// source that took longer than two seconds to answer.
func (a *app) cardSignalRow(c *ui.Context, s cardSignal) {
	p := paletteFor(c)
	dot := p.warning
	switch s.level {
	case cardLevelGood:
		dot = p.success
	case cardLevelPoor:
		dot = p.danger
	}
	ui.Row(c).Gap(4).AlignItems(ui.Center).Label(s.label()).PassThrough().Children(func() {
		ui.Box(c).Width(6).Height(6).Radius(3).Background(dot).Shrink(0).PassThrough()
		ui.Text(c, s.text()).FontSize(10.5).TextColor(p.textMuted).SingleLine().PassThrough()
	})
}

// pictureSizeRe finds an explicit picture size in a remark string. "HD", "BD"
// pictureRank maps a picture label from aggQualities to a 1-based rank.
// Unknown labels rank 0 so a group's best label is simply the highest rank.
func pictureRank(label string) int {
	if label == "" {
		return 0
	}
	// Several entries share a label (hd/高清), so rank by distinct labels in
	// table order: TC=1, HD=2, BD=3, 720P=4, 1080P=5, 4K=6.
	rank := 0
	seen := make(map[string]bool, 6)
	for _, q := range aggQualities {
		if seen[q.label] {
			continue
		}
		seen[q.label] = true
		rank++
		if q.label == label {
			return rank
		}
	}
	return 0
}

// qualityFromRemarks reads the picture label out of the source's own remark
// text, using the same tag table the site-search cards use so both surfaces
// agree on what "1080P" means. An episode count such as "更新至1080集" is not a
// resolution: that substring is removed before matching.
func qualityFromRemarks(remarks string) (string, int) {
	cleaned := episodeCountRe.ReplaceAllString(remarks, "")
	label := bestQuality(cleaned)
	return label, pictureRank(label)
}

// episodeCountRe matches "1080集" / "720话" style counts, which would otherwise
// read as a picture size.
var episodeCountRe = regexp.MustCompile(`(?i)(2160|4k|1080|720|480|360)\s*[集话話期]`)

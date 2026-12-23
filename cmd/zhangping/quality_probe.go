package main

import (
	"net/url"
	"strconv"
	"strings"
)

// This file is the picture-size half of a search card's quality label. A site's
// vod_remarks often says only "更新至31集", so the label has to come from the
// stream itself: a master playlist states RESOLUTION outright, and a plain
// media playlist does not — there the first segment's H.264 SPS carries the
// picture size, which is what the player would report a moment after starting.

// qualityLabelForSize turns a decoded picture size into the label the cards and
// the player both use. The short edge decides — 3840×2160 is 4K, 1080×1920
// vertical is still 1080P — and a long edge alone rescues scope prints, whose
// short edge is cropped away (1920×800 reads 1080P, not 480P).
func qualityLabelForSize(w, h int) string {
	long, short := max(w, h), min(w, h)
	switch {
	case short >= 2000 || long >= 3700:
		return "4K"
	case short >= 1000 || long >= 1900:
		return "1080P"
	case short >= 700 || long >= 1250:
		return "720P"
	case short >= 460 || long >= 830:
		return "480P"
	case short >= 300 || long >= 560:
		return "360P"
	}
	return ""
}

// hlsMasterResolution returns the largest RESOLUTION a master playlist offers.
// A media playlist has no variants and returns false.
func hlsMasterResolution(playlist string) (int, int, bool) {
	bestW, bestH := 0, 0
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF") {
			continue
		}
		for _, attr := range strings.Split(line, ",") {
			attr = strings.TrimSpace(attr)
			if !strings.HasPrefix(attr, "RESOLUTION=") {
				continue
			}
			value := strings.TrimPrefix(attr, "RESOLUTION=")
			parts := strings.SplitN(value, "x", 2)
			if len(parts) != 2 {
				continue
			}
			w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
			h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
			if errW != nil || errH != nil || w <= 0 || h <= 0 {
				continue
			}
			if w*h > bestW*bestH {
				bestW, bestH = w, h
			}
		}
	}
	return bestW, bestH, bestW > 0 && bestH > 0
}

// hlsFirstSegment returns the first media segment of a media playlist, resolved
// against the playlist's own address. Empty when the playlist only lists
// variants: those are another playlist, not a segment.
func hlsFirstSegment(playlist, playlistURL string) string {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ref, err := url.Parse(line)
		if err != nil {
			continue
		}
		return base.ResolveReference(ref).String()
	}
	return ""
}

// hlsLastSegment returns the newest media segment a media playlist lists (the
// last non-comment line). Some IPTV relays keep expired segments at the head
// of the playlist — before #EXT-X-MEDIA-SEQUENCE — so the first listed one is
// already gone while the tail still plays.
func hlsLastSegment(playlist, playlistURL string) string {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return ""
	}
	last := ""
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ref, err := url.Parse(line)
		if err != nil {
			continue
		}
		last = base.ResolveReference(ref).String()
	}
	return last
}

// hlsFirstVariant returns the first variant playlist of a master playlist.
func hlsFirstVariant(playlist, playlistURL string) string {
	base, err := url.Parse(playlistURL)
	if err != nil {
		return ""
	}
	next := false
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF") {
			next = true
			continue
		}
		if !next || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ref, err := url.Parse(line)
		if err != nil {
			continue
		}
		return base.ResolveReference(ref).String()
	}
	return ""
}

// tsSPS finds the first H.264 or HEVC sequence parameter set in MPEG-TS payload
// bytes and decodes the picture size from it. Scanning raw payload for start
// codes is enough here: false positives fail the SPS parse and are skipped, and
// a real stream repeats its SPS at every keyframe.
//
// HEVC 必须单独认：4K 频道（CCTV-4K、CCTV-16、东方卫视4K）几乎全是 HEVC，
// 只找 H.264 的 SPS 会让它们永远「探不出画质」，卡片上连 4K 都标不出来。
func tsSPS(data []byte) (int, int, bool) {
	for i := 0; i+4 <= len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 || data[i+2] != 1 {
			continue
		}
		header := data[i+3]
		end := len(data)
		for j := i + 4; j+3 < len(data); j++ {
			if data[j] == 0 && data[j+1] == 0 && (data[j+2] == 1 || data[j+2] == 0 && data[j+3] == 1) {
				end = j
				break
			}
		}
		if header&0x1F == 7 {
			if w, h, ok := h264SPSSize(data[i+3 : min(end, i+3+512)]); ok {
				return w, h, true
			}
		}
		// HEVC 的 nal_unit_type 是 6 位（forbidden_zero_bit 之后），SPS 为 33。
		if header&0x80 == 0 && (header>>1)&0x3F == 33 {
			if w, h, ok := hevcSPSSize(data[i+3 : min(end, i+3+512)]); ok {
				return w, h, true
			}
		}
	}
	return 0, 0, false
}

// hevcSPSSize decodes the picture size of an HEVC SPS NAL unit (header
// included), following ITU-T H.265 §7.3.2.2.
func hevcSPSSize(nal []byte) (int, int, bool) {
	if len(nal) < 8 || nal[0]&0x80 != 0 || (nal[0]>>1)&0x3F != 33 {
		return 0, 0, false
	}
	r := &bitReader{data: unescapeRBSP(nal[2:])}
	r.u(4) // sps_video_parameter_set_id
	maxSubLayersMinus1 := r.u(3)
	r.u(1) // sps_temporal_id_nesting_flag
	// profile_tier_level(1, sps_max_sub_layers_minus1)
	r.u(2 + 1 + 5) // general_profile_space、general_tier_flag、general_profile_idc
	r.u(32)        // general_profile_compatibility_flags
	r.u(48)        // general_constraint_indicator_flags
	r.u(8)         // general_level_idc
	profilePresent := make([]bool, maxSubLayersMinus1)
	levelPresent := make([]bool, maxSubLayersMinus1)
	for i := range profilePresent {
		profilePresent[i] = r.u(1) == 1
		levelPresent[i] = r.u(1) == 1
	}
	if maxSubLayersMinus1 > 0 {
		for i := maxSubLayersMinus1; i < 8; i++ {
			r.u(2) // reserved_zero_2bits
		}
	}
	for i := 0; i < int(maxSubLayersMinus1); i++ {
		if profilePresent[i] {
			r.u(2 + 1 + 5)
			r.u(32)
			r.u(48)
		}
		if levelPresent[i] {
			r.u(8)
		}
	}
	r.ue() // sps_seq_parameter_set_id
	chroma := r.ue()
	if chroma == 3 {
		r.u(1) // separate_colour_plane_flag
	}
	width := r.ue()
	height := r.ue()
	var cropLeft, cropRight, cropTop, cropBottom uint32
	if r.u(1) == 1 { // conformance_window_flag
		cropLeft, cropRight = r.ue(), r.ue()
		cropTop, cropBottom = r.ue(), r.ue()
	}
	if r.failed {
		return 0, 0, false
	}
	// 4:2:0 的裁剪单位是 2×2，4:2:2 是 2×1，4:4:4 与单色是 1×1。
	subW, subH := uint32(1), uint32(1)
	switch chroma {
	case 1:
		subW, subH = 2, 2
	case 2:
		subW, subH = 2, 1
	}
	w := int(width) - int(subW*(cropLeft+cropRight))
	h := int(height) - int(subH*(cropTop+cropBottom))
	if w < 64 || h < 64 || w > 8192 || h > 8192 {
		return 0, 0, false
	}
	return w, h, true
}

// h264SPSSize decodes the picture size of an H.264 SPS NAL unit (header
// included), following the syntax in ITU-T H.264 §7.3.2.1.
func h264SPSSize(nal []byte) (int, int, bool) {
	if len(nal) < 4 || nal[0]&0x1F != 7 {
		return 0, 0, false
	}
	r := &bitReader{data: unescapeRBSP(nal[1:])}
	profile := r.u(8)
	r.u(8) // constraint flags and reserved bits
	r.u(8) // level_idc
	r.ue() // seq_parameter_set_id
	chroma := uint32(1)
	separateColourPlane := uint32(0)
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma = r.ue()
		if chroma == 3 {
			separateColourPlane = r.u(1)
		}
		r.ue() // bit_depth_luma_minus8
		r.ue() // bit_depth_chroma_minus8
		r.u(1) // qpprime_y_zero_transform_bypass_flag
		if r.u(1) == 1 {
			lists := 8
			if chroma == 3 {
				lists = 12
			}
			for i := 0; i < lists; i++ {
				if r.u(1) != 1 {
					continue
				}
				count := 16
				if i >= 6 {
					count = 64
				}
				last, next := int32(8), int32(8)
				for range count {
					if next != 0 {
						next = (last + r.se() + 256) % 256
					}
					last = next
				}
			}
		}
	}
	r.ue() // log2_max_frame_num_minus4
	switch r.ue() {
	case 0:
		r.ue() // log2_max_pic_order_cnt_lsb_minus4
	case 1:
		r.u(1) // delta_pic_order_always_zero_flag
		r.se() // offset_for_non_ref_pic
		r.se() // offset_for_top_to_bottom_field
		n := r.ue()
		for i := uint32(0); i < n && i < 256; i++ {
			r.se()
		}
	}
	r.ue() // max_num_ref_frames
	r.u(1) // gaps_in_frame_num_value_allowed_flag
	widthMbs := r.ue() + 1
	heightMapUnits := r.ue() + 1
	frameMbsOnly := r.u(1)
	if frameMbsOnly == 0 {
		r.u(1) // mb_adaptive_frame_field_flag
	}
	r.u(1) // direct_8x8_inference_flag
	var cropLeft, cropRight, cropTop, cropBottom uint32
	if r.u(1) == 1 {
		cropLeft, cropRight = r.ue(), r.ue()
		cropTop, cropBottom = r.ue(), r.ue()
	}
	if r.failed {
		return 0, 0, false
	}
	subW, subH := uint32(1), uint32(1)
	switch chroma {
	case 1:
		subW, subH = 2, 2
	case 2:
		subW, subH = 2, 1
	}
	if separateColourPlane == 1 {
		subW, subH = 1, 1
	}
	cropUnitX := subW
	cropUnitY := subH * (2 - frameMbsOnly)
	width := int(widthMbs*16) - int(cropUnitX*(cropLeft+cropRight))
	height := int((2-frameMbsOnly)*heightMapUnits*16) - int(cropUnitY*(cropTop+cropBottom))
	if width < 64 || height < 64 || width > 8192 || height > 8192 {
		return 0, 0, false
	}
	return width, height, true
}

// unescapeRBSP drops the emulation-prevention bytes an H.264 bytestream inserts
// so a payload never contains a start code.
func unescapeRBSP(in []byte) []byte {
	out := make([]byte, 0, len(in))
	zeros := 0
	for _, b := range in {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, b)
	}
	return out
}

// bitReader reads the big-endian bit fields an SPS is written in, including the
// Exp-Golomb codes.
type bitReader struct {
	data   []byte
	pos    int // in bits
	failed bool
}

func (r *bitReader) u(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		if r.pos >= len(r.data)*8 {
			r.failed = true
			return 0
		}
		bit := (r.data[r.pos>>3] >> (7 - uint(r.pos&7))) & 1
		r.pos++
		v = v<<1 | uint32(bit)
	}
	return v
}

func (r *bitReader) ue() uint32 {
	zeros := 0
	for {
		if r.pos >= len(r.data)*8 {
			r.failed = true
			return 0
		}
		bit := (r.data[r.pos>>3] >> (7 - uint(r.pos&7))) & 1
		r.pos++
		if bit == 1 {
			break
		}
		zeros++
		if zeros > 31 {
			r.failed = true
			return 0
		}
	}
	if zeros == 0 {
		return 0
	}
	return (1 << uint(zeros)) - 1 + r.u(zeros)
}

func (r *bitReader) se() int32 {
	v := r.ue()
	if v&1 == 1 {
		return int32((v + 1) / 2)
	}
	return -int32(v / 2)
}


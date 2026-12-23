package main

import (
	"bytes"
	"context"
	"image"
	"math"
	"net/http"
	"sync"
	"time"

	"zhangping/internal/httpx"
	"github.com/egoist/mygo/ui"
)

// P2 完整版：按行的海报取色，让删除时碎出来的粒子带着那一行自己的颜色。
//
// 为什么不在绘制时现取：取色要下载 + 解码一张海报（几十上百 KB），放在点删除
// 的那一刻做会把那一刻卡掉。所以改成"行在屏上出现时就顺手排一次取色"，结果
// 进一张按 URL 索引的表；真删除时只查表，查不到就用主题主色兜底——取色是锦上
// 添花，不该成为删除能否顺畅的前提。
//
// 也不复用 ui/netimage 的图片：那边给的是上传到 GPU 的 Bitmap，拿不回像素。
// 这里走同一套 transport（Douban 的 Referer、媒体服务器的 token、字节与尺寸
// 预算都在 posterRoundTripper 里），只是解码后自己采样。
const (
	posterTintSamples   = 44   // 采样网格边长：44×44 ≈ 2k 个点，够定主色又够便宜
	posterTintCacheMax  = 256  // 最多记多少个 URL 的主色
	posterTintInflight  = 4    // 同时在取的张数
	posterTintSatFloor  = 0.5  // 挑出来的颜色至少这么艳
	posterTintValFloor  = 0.62 // 亮度下限：深色底上的小方点太暗就看不见
	posterTintValCeil   = 0.95 // 亮度上限：纯白会跟高光撞
	posterTintWhitenMix = 0.18 // 往白里掺一点，小面积发光更像"碎屑"而不是"色块"
)

type posterTintState struct {
	mu      sync.Mutex
	colors  map[string]ui.Color
	pending map[string]bool
	slots   chan struct{}
}

// posterTint 查这一行海报的主色；第二个返回值是"有没有取到"。
func (a *app) posterTint(raw string) (ui.Color, bool) {
	if raw == "" {
		return ui.Transparent, false
	}
	s := &a.posterTints
	s.mu.Lock()
	c, ok := s.colors[raw]
	s.mu.Unlock()
	return c, ok
}

// requestPosterTint 排一次后台取色。同一个 URL 只取一次，失败也不会反复重试。
func (a *app) requestPosterTint(raw string) {
	if raw == "" || a.closed {
		return
	}
	s := &a.posterTints
	s.mu.Lock()
	if s.colors == nil {
		s.colors = map[string]ui.Color{}
		s.pending = map[string]bool{}
		s.slots = make(chan struct{}, posterTintInflight)
	}
	if _, ok := s.colors[raw]; ok || s.pending[raw] {
		s.mu.Unlock()
		return
	}
	s.pending[raw] = true
	s.mu.Unlock()

	go func() {
		select {
		case s.slots <- struct{}{}:
		case <-time.After(20 * time.Second):
			s.finishPosterTint(raw, ui.Transparent, false)
			return
		}
		defer func() { <-s.slots }()

		ctx, cancel := context.WithTimeout(context.Background(), posterTimeout)
		defer cancel()
		img, err := fetchPosterPicture(ctx, raw)
		if err != nil {
			s.finishPosterTint(raw, ui.Transparent, false)
			return
		}
		c, ok := posterTintFromImage(img)
		s.finishPosterTint(raw, c, ok)
	}()
}

func (s *posterTintState) finishPosterTint(raw string, c ui.Color, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, raw)
	if !ok {
		return
	}
	if len(s.colors) >= posterTintCacheMax {
		// 表满就整张丢掉重来：主色是纯优化，没必要为它维护淘汰队列。
		s.colors = map[string]ui.Color{}
	}
	s.colors[raw] = c
}

// fetchPosterPicture 取一张海报的像素，走和 netimage 相同的 transport 与预算。
func fetchPosterPicture(ctx context.Context, raw string) (image.Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := posterNetClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, errPosterTintStatus
	}
	data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, maxPosterBytes)
	if err != nil {
		return nil, err
	}
	if exceeded {
		return nil, errPosterTintSize
	}
	if err := validatePosterBytes(data); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return img, nil
}

var (
	errPosterTintStatus = &posterTintError{"海报取色：状态异常"}
	errPosterTintSize   = &posterTintError{"海报取色：超出字节预算"}
)

type posterTintError struct{ msg string }

func (e *posterTintError) Error() string { return e.msg }

// posterTintFromImage 从一张图里挑"最像主色"的那一档颜色。
//
// 不用平均色：海报多半是深底 + 一块亮主体，平均下来是一片灰。改成按色相分 12
// 个桶，用"鲜艳程度 × 亮度适中程度"给每个像素加权，取权重最高的桶的平均值——
// 主体那块颜色会自己浮出来。挑不到（黑白海报、全糊）就报 false，交给主色兜底。
func posterTintFromImage(img image.Image) (ui.Color, bool) {
	if img == nil {
		return ui.Transparent, false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ui.Transparent, false
	}
	stepX := max(1, w/posterTintSamples)
	stepY := max(1, h/posterTintSamples)

	var binWeight [12]float64
	var binR, binG, binB [12]float64
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			r16, g16, b16, a16 := img.At(x, y).RGBA()
			if a16 < 0x2000 {
				continue
			}
			r := float64(r16>>8) / 255
			g := float64(g16>>8) / 255
			bl := float64(b16>>8) / 255
			hue, sat, val := rgbToHSV(r, g, bl)
			if val < 0.12 || sat < 0.08 {
				continue // 近黑、近灰的像素对"主色"没贡献
			}
			// 亮度越接近 0.6、越鲜艳，权重越高。
			wgt := sat * (1 - math.Abs(val-0.6)/0.6)
			if wgt <= 0 {
				continue
			}
			i := int(hue/30) % 12
			binWeight[i] += wgt
			binR[i] += r * wgt
			binG[i] += g * wgt
			binB[i] += bl * wgt
		}
	}
	best, bestW := -1, 0.0
	for i, wgt := range binWeight {
		if wgt > bestW {
			best, bestW = i, wgt
		}
	}
	if best < 0 || bestW <= 0 {
		return ui.Transparent, false
	}
	r := binR[best] / bestW
	g := binG[best] / bestW
	bl := binB[best] / bestW
	hue, sat, val := rgbToHSV(r, g, bl)
	sat = math.Min(0.92, math.Max(sat, posterTintSatFloor))
	val = math.Min(posterTintValCeil, math.Max(val, posterTintValFloor))
	r, g, bl = hsvToRGB(hue, sat, val)
	// 掺一点白，小方点的边缘才不会显脏。
	r = r*(1-posterTintWhitenMix) + posterTintWhitenMix
	g = g*(1-posterTintWhitenMix) + posterTintWhitenMix
	bl = bl*(1-posterTintWhitenMix) + posterTintWhitenMix
	return ui.RGBA(uint8(r*255+0.5), uint8(g*255+0.5), uint8(bl*255+0.5), 1), true
}

func rgbToHSV(r, g, b float64) (h, s, v float64) {
	mx := math.Max(r, math.Max(g, b))
	mn := math.Min(r, math.Min(g, b))
	d := mx - mn
	v = mx
	if mx > 0 {
		s = d / mx
	}
	if d == 0 {
		return 0, s, v
	}
	switch mx {
	case r:
		h = math.Mod((g-b)/d, 6)
	case g:
		h = (b-r)/d + 2
	default:
		h = (r-g)/d + 4
	}
	h *= 60
	if h < 0 {
		h += 360
	}
	return h, s, v
}

func hsvToRGB(h, s, v float64) (r, g, b float64) {
	c := v * s
	hp := math.Mod(h/60, 6)
	x := c * (1 - math.Abs(math.Mod(hp, 2)-1))
	switch int(hp) {
	case 0:
		r, g, b = c, x, 0
	case 1:
		r, g, b = x, c, 0
	case 2:
		r, g, b = 0, c, x
	case 3:
		r, g, b = 0, x, c
	case 4:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	m := v - c
	return r + m, g + m, b + m
}

package main

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/egoist/mygo/ui"
)

// 沉浸光感 P2：删除粒子消散。
//
// 删掉的行不直接消失，而是就地碎成一把小方点，向外、向上散开再被重力拽下去，
// 半秒多到一秒淡干净。做法上有两点是刻意的：
//
//   - 位置全部是解析式。每颗粒子只记出生点、初速、寿命，位置由「经过的时间」
//     直接算出来，不逐帧积分。这样拖动窗口、掉帧、从后台回来都不会算出漂移，
//     也省掉一帧一次的累加开销。
//   - 动画在绘制期走。用 Painter.Now() 取帧时间，用 AnimationFrameRate 要下一
//     帧——不重建视图、不跑布局，粒子只在画布里动。撒完就停，静止时是一个
//     不存在的元素（a.debris == nil）。
//
// 颜色按行走：行在屏上出现时就顺手排一次海报取色（见 poster_tint.go），删除时
// 查表拿这一行自己的主色，查不到才用主题主色兜底。强档比均衡档多一倍量、余韵
// 更长；弱档、关档、系统开了「减少动态效果」时一律不撒，行直接消失。
const (
	debrisBudgetBalanced = 120                   // 均衡档一次最多多少颗
	debrisBudgetStrong   = 220                   // 强档：计划里 180~240
	debrisGravity        = 1500                  // 重力，DIP/s²
	debrisStagger        = 26 * time.Millisecond // 行与行之间错开多久
	debrisFrame          = 60                    // 画布重绘上限，fps
)

// debrisQuota 是这一次删除的总额度，按档位取。
func (a *app) debrisQuota() int {
	if currentLightLevel == lightStrong {
		return debrisBudgetStrong
	}
	return debrisBudgetBalanced
}

// debrisLifeSpan 是单颗寿命的取值区间：强档飞得更慢、余韵更长。
func debrisLifeSpan(strong bool) (short, long time.Duration) {
	if strong {
		return 700 * time.Millisecond, 980 * time.Millisecond
	}
	return 520 * time.Millisecond, 720 * time.Millisecond
}

// debrisPiece 是一颗粒子。x/y 是出生点（窗口 DIP），delay 是相对开场的延迟。
type debrisPiece struct {
	x, y  float32
	vx    float32
	vy    float32
	size  float32
	peak  float32
	delay time.Duration
	life  time.Duration
	tint  ui.Color
}

// debrisField 是一次删除撒出去的全部粒子。
type debrisField struct {
	t0     time.Time
	until  time.Time
	pieces []debrisPiece
}

// spawnDebris 按被删行的矩形撒一把粒子。
//
// keys 的顺序就是撒的顺序：越靠上的行越早起跳，于是整片看起来是"从上面一路
// 碎下来"，而不是所有行同时炸开。
func (a *app) spawnDebris(keys []string) {
	if !a.debrisAllowed || len(keys) == 0 {
		return
	}
	quota := a.debrisQuota()
	// 单删一行时额度全给它（一行 1300px 宽，少了铺不开），批量删时按行均分，
	// 总数仍收在 quota 附近。上限比"均分结果"稍紧一档，免得一行的粒子糊成一片。
	capPer := 56
	if quota > debrisBudgetBalanced {
		capPer = 120
	}
	per := min(max(quota/len(keys), 10), capPer)
	lifeShort, lifeLong := debrisLifeSpan(quota > debrisBudgetBalanced)
	lifeSpan := float32((lifeLong - lifeShort).Seconds())

	now := time.Now()
	field := &debrisField{t0: now}
	last := time.Duration(0)
	for i, key := range keys {
		r, ok := a.historyRowRects[key]
		if !ok || r.W < 8 || r.H < 8 {
			// 没记到矩形（那一行这帧没建出来，比如滚到屏外）就跳过，
			// 不拿别的位置硬凑，免得粒子从莫名其妙的地方冒出来。
			continue
		}
		// 这一行自己的主色；取色还没回来就用主题主色兜底。
		tint := a.debrisTint
		if c, ok := a.historyRowTints[key]; ok {
			tint = c
		}
		delay := time.Duration(i) * debrisStagger
		for j := 0; j < per; j++ {
			life := lifeShort + time.Duration(rand.Float32()*lifeSpan*float32(time.Second))
			if d := delay + life; d > last {
				last = d
			}
			field.pieces = append(field.pieces, debrisPiece{
				x:     r.X + r.W*(0.06+0.88*rand.Float32()),
				y:     r.Y + r.H*(0.22+0.58*rand.Float32()),
				vx:    (rand.Float32() - 0.5) * 320,
				vy:    -60 - rand.Float32()*200,
				size:  3 + rand.Float32()*3.4,
				peak:  0.6 + rand.Float32()*0.35,
				delay: delay + time.Duration(rand.Float32()*70)*time.Millisecond,
				life:  life,
				tint:  tint,
			})
		}
	}
	if len(field.pieces) == 0 {
		return
	}
	field.until = now.Add(last + 40*time.Millisecond)
	a.debris = field
}

// noteHistoryRow 在构建行的时候记下它的窗口矩形和这一行的粒子颜色。
//
// Bounds 是上一帧的盒子（新出现的元素是空的），所以在屏上待了至少一帧的行才
// 有值——正好，要删的行本来就摆在那儿。
//
// 颜色顺手在这里排一次后台取色：行在屏上 = 它随时可能被删，提前备好主色，
// 真删的时候就不用等下载解码。取回来之前（或者取失败）用主题主色。
func (a *app) noteHistoryRow(key string, el ui.Element, posterURL string) {
	r := el.Bounds()
	if r.W < 8 || r.H < 8 {
		return
	}
	if a.historyRowRects == nil {
		a.historyRowRects = map[string]ui.Rect{}
	}
	a.historyRowRects[key] = r
	if c, ok := a.posterTint(posterURL); ok {
		if a.historyRowTints == nil {
			a.historyRowTints = map[string]ui.Color{}
		}
		a.historyRowTints[key] = c
		return
	}
	a.requestPosterTint(posterURL)
}

// tickDebris 在一帧开始时丢掉已经撒完的那一场。
func (a *app) tickDebris(now time.Time) {
	if a.debris != nil && now.After(a.debris.until) {
		a.debris = nil
	}
}

// debrisLayer 是粒子画布：铺满窗口、不吃点击、压在内核内容之上。
func (a *app) debrisLayer(c *ui.Context) {
	d := a.debris
	if d == nil {
		return
	}
	ui.Box(c.Key("debris-layer")).Absolute().Fill().PassThrough().
		Draw(func(pt *ui.Painter, r ui.Rect) {
			elapsed := pt.Now().Sub(d.t0)
			for _, pc := range d.pieces {
				lt := elapsed - pc.delay
				if lt <= 0 || lt >= pc.life {
					continue
				}
				t := float32(lt.Seconds())
				k := float32(lt) / float32(pc.life)
				x := pc.x + pc.vx*t
				y := pc.y + pc.vy*t + 0.5*debrisGravity*t*t
				fade := float32(math.Pow(float64(1-k), 1.5))
				s := pc.size * (1 - 0.3*k)
				pt.Fill(ui.Rect{
					X: x - r.X - s/2,
					Y: y - r.Y - s/2,
					W: s,
					H: s,
				}, pc.tint.Alpha(pc.peak*fade), s/2)
			}
			// 只要还有粒子在飞就要下一帧；撒完自然没人要，画布就静了。
			pt.AnimationFrameRate(debrisFrame)
		})
}

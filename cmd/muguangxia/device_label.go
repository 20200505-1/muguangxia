package main

import (
	"strings"
	"sync"
)

// deviceAliases 记住「这个 IP 报过什么机型」。FTP 没有 UA 可读，
// 但同一台手机只要走过网页或 WebDAV，这里就有它的型号，传上来的文件也认得出来。
var deviceAliases struct {
	mu   sync.Mutex
	byIP map[string]string
}

// noteDeviceAlias 记下一次「IP → 机型」，认不出机型的不用记。
func noteDeviceAlias(ip, label string) {
	if ip == "" || label == "" {
		return
	}
	deviceAliases.mu.Lock()
	defer deviceAliases.mu.Unlock()
	if deviceAliases.byIP == nil {
		deviceAliases.byIP = map[string]string{}
	}
	deviceAliases.byIP[ip] = label
}

// deviceAliasForIP 查这台 IP 上次报的机型，没有就返回空串。
func deviceAliasForIP(ip string) string {
	if ip == "" {
		return ""
	}
	deviceAliases.mu.Lock()
	defer deviceAliases.mu.Unlock()
	return deviceAliases.byIP[ip]
}

// deviceInfo 是从 User-Agent 里能抠出来的设备信息。
// 界面要的是「这台是哪台」，所以品牌和型号比「安卓手机」有用得多。
type deviceInfo struct {
	Brand string // 华为 / 小米 / 三星 / OPPO / vivo ...
	Model string // ELS-AN00 / 2211133C / SM-S918B / Pixel 7
}

// label 把品牌和型号拼成一句，认不出来就返回空串，交给调用方兜底。
func (d deviceInfo) label() string {
	switch {
	case d.Model == "":
		return ""
	case d.Brand == "":
		return d.Model
	default:
		return d.Brand + " " + d.Model
	}
}

// parseDeviceUA 从 UA 里读机型。安卓浏览器的 UA 是
// "(Linux; Android 13; 2211133C Build/TKQ1)"，中间那截就是机型；
// 华为、三星、OPPO、vivo 的型号都直接写在这儿，读出来就能分清是哪台手机。
func parseDeviceUA(agent string) deviceInfo {
	if strings.TrimSpace(agent) == "" {
		return deviceInfo{}
	}
	if !strings.Contains(strings.ToLower(agent), "android") {
		return deviceInfo{}
	}
	model := androidModelToken(agent)
	if model == "" {
		return deviceInfo{}
	}
	brand := deviceBrand(model)
	// 有些 UA 把品牌写在型号前面（HUAWEI Mate 30 Pro），拼标签时会重复，先剥掉。
	model = trimBrandPrefix(model)
	return deviceInfo{Brand: brand, Model: model}
}

// androidModelToken 取 "Android <版本>;" 后面那截，去掉 Build 尾巴和标记位。
func androidModelToken(agent string) string {
	idx := strings.Index(strings.ToLower(agent), "android")
	if idx < 0 {
		return ""
	}
	rest := agent[idx+len("android"):]
	// 跳过版本号：空格 + 数字和点，然后是分隔符。
	rest = strings.TrimLeft(rest, " ")
	end := 0
	for end < len(rest) && (rest[end] == '.' || (rest[end] >= '0' && rest[end] <= '9')) {
		end++
	}
	rest = strings.TrimLeft(rest[end:], " ")
	if !strings.HasPrefix(rest, ";") {
		return ""
	}
	rest = strings.TrimLeft(rest[1:], " ")
	// 到分号或右括号为止。
	if cut := strings.IndexAny(rest, ";)("); cut >= 0 {
		rest = rest[:cut]
	}
	// 去掉 "Build/xxx" 尾巴。
	lower := strings.ToLower(rest)
	if cut := strings.Index(lower, "build"); cut >= 0 {
		rest = rest[:cut]
	}
	model := strings.TrimSpace(rest)
	// 有些 UA 只写语言、wv 这类标记，不是机型。
	switch strings.ToLower(model) {
	case "", "wv", "k", "mobile", "zh-cn", "en-us", "en", "tablet":
		return ""
	}
	if len(model) < 2 || len(model) > 40 {
		return ""
	}
	// 「Linux」这种是平台名，不是机型。
	if strings.EqualFold(model, "linux") {
		return ""
	}
	return model
}

// deviceBrand 用型号前缀猜品牌。猜错了也只是少个前缀，型号本身还是准的。
func deviceBrand(model string) string {
	upper := strings.ToUpper(model)
	if strings.Contains(upper, "HUAWEI") {
		return "华为"
	}
	if strings.Contains(upper, "HONOR") || strings.Contains(upper, "荣耀") {
		return "荣耀"
	}
	if strings.Contains(upper, "REDMI") {
		return "红米"
	}
	if strings.Contains(upper, "XIAOMI") {
		return "小米"
	}
	if xiaomiModelCode(upper) {
		return "小米"
	}
	// 常见型号前缀表，按字母顺序收着，避免一长串 if。
	for _, rule := range deviceBrandPrefixes {
		if strings.HasPrefix(upper, rule.prefix) {
			return rule.brand
		}
	}
	return ""
}

// trimBrandPrefix 去掉型号前面重复的品牌词：HUAWEI Mate 30 Pro → Mate 30 Pro。
func trimBrandPrefix(model string) string {
	lower := strings.ToLower(model)
	for _, brand := range []string{"huawei", "honor", "xiaomi", "redmi", "oppo", "vivo", "realme", "samsung", "google", "oneplus", "meizu", "sony", "motorola"} {
		if strings.HasPrefix(lower, brand+" ") {
			trimmed := strings.TrimSpace(model[len(brand):])
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return model
}

// xiaomiModelCode 认小米/红米的型号码：M2101K9AG、2211133C、22021211RC 这类。
func xiaomiModelCode(model string) bool {
	digits := func(s string) bool {
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return s != ""
	}
	// M + 四位数字开头：老一点的机型码。
	if len(model) >= 6 && model[0] == 'M' && digits(model[1:5]) {
		return true
	}
	// 两位年份 + 一串数字 + 字母收尾：2211133C、22021211RC 这类。
	if len(model) >= 7 && digits(model[:2]) {
		i := 2
		for i < len(model) && model[i] >= '0' && model[i] <= '9' {
			i++
		}
		if i-2 >= 4 && i < len(model) {
			return true
		}
	}
	return false
}

var deviceBrandPrefixes = []struct {
	prefix string
	brand  string
}{
	// 三星：SM-/GT-/SCH-/SGH-/SMX-
	{"SM-", "三星"},
	{"GT-", "三星"},
	{"SCH-", "三星"},
	{"SGH-", "三星"},
	// 华为/荣耀：Mate、P 系列、nova、畅享的型号都是两三字母 + 短横线。
	{"ELS-", "华为"}, {"VOG-", "华为"}, {"LIO-", "华为"}, {"NOH-", "华为"},
	{"ALN-", "华为"}, {"ANA-", "华为"}, {"JAD-", "华为"}, {"TAS-", "华为"},
	{"MAA-", "华为"}, {"BRA-", "华为"}, {"ELE-", "华为"}, {"CLT-", "华为"},
	{"PCT-", "华为"}, {"HMA-", "华为"}, {"HBN-", "华为"}, {"ELP-", "华为"},
	{"BLA-", "华为"}, {"MNA-", "华为"}, {"EVA-", "华为"}, {"NXT-", "华为"},
	{"VIE-", "华为"}, {"WAS-", "华为"}, {"DLI-", "华为"}, {"FIG-", "华为"},
	{"LLD-", "华为"}, {"EML-", "华为"}, {"PAR-", "华为"}, {"INE-", "华为"},
	{"SNE-", "华为"}, {"YAL-", "华为"}, {"CHM-", "华为"}, {"RNE-", "华为"},
	{"BND-", "华为"}, {"FCP-", "华为"}, {"NCO-", "华为"}, {"MHA-", "华为"},
	{"LON-", "华为"}, {"DUK-", "华为"}, {"STF-", "华为"}, {"BKL-", "华为"},
	{"ANE-", "华为"}, {"HRY-", "华为"}, {"MAR-", "华为"},
	// 荣耀（分家后）：RLI/BVL/ANY/CRT 等
	{"RLI-", "荣耀"}, {"BVL-", "荣耀"}, {"ANY-", "荣耀"}, {"CRT-", "荣耀"},
	// OPPO / 一加 / 真我
	{"CPH", "OPPO"}, {"PCH", "OPPO"}, {"PGT", "OPPO"}, {"PFF", "OPPO"},
	{"RMX", "realme"},
	// vivo / iQOO
	{"V2", "vivo"}, {"V1", "vivo"}, {"V0", "vivo"}, {"I2", "iQOO"},
	// 魅族
	{"MZ-", "魅族"}, {"M18", "魅族"}, {"M19", "魅族"}, {"M20", "魅族"},
	// 谷歌
	{"PIXEL", "Google"}, {"NEXUS", "Google"},
	// 索尼
	{"XQ-", "索尼"}, {"SO-", "索尼"},
	// 摩托罗拉
	{"XT", "摩托罗拉"},
	// 一加：KB/LE/NE/IN/HD 开头的老型号
	{"KB2", "一加"}, {"LE2", "一加"}, {"NE2", "一加"}, {"IN2", "一加"},
}
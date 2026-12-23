package main

import (
	"strings"
)

// logoKey 把频道名压成一个查表键：小写，去掉空格和常见的分隔符号，让
// "CCTV-1 综合"、"cctv1"、"CCTV1 综合" 落到同一张台标上。
func logoKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case ' ', '\t', '-', '_', '·', '（', '）', '(', ')', '　', '|':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// logoQualitySuffix 是频道名末尾常见的画质标记，查不到原样时剥掉再试一次。
var logoQualitySuffix = []string{"超高清", "高清", "超清", "4k", "8k", "hd", "sd"}

func trimLogoQuality(key string) (base string, changed bool) {
	for _, suffix := range logoQualitySuffix {
		if strings.HasSuffix(key, suffix) && len(key) > len(suffix) {
			return strings.TrimSuffix(key, suffix), true
		}
	}
	return key, false
}

// channelLogoFile 返回台标库里的文件名（不含 .png），查不到返回空串。
func channelLogoFile(name string) string {
	key := logoKey(name)
	if key == "" {
		return ""
	}
	for _, candidate := range channelLogoKeys(key) {
		if file, ok := channelLogoFiles[candidate]; ok {
			return file
		}
	}
	return ""
}

// channelLogoKeys 按优先级给出查表用的候选键。
func channelLogoKeys(key string) []string {
	keys := []string{key}
	if cctv := cctvLogoKey(key); cctv != "" {
		keys = append(keys, cctv)
	}
	if base, changed := trimLogoQuality(key); changed {
		keys = append(keys, base)
		if cctv := cctvLogoKey(base); cctv != "" {
			keys = append(keys, cctv)
		}
	}
	// CGTN 的子频道用中文后缀区分（CGTN西语 / CGTN纪录），编号规则同 CCTV。
	if rest, ok := strings.CutPrefix(key, "cgtn"); ok && rest != "" {
		if cgtn := leadingHan(rest); cgtn != "" {
			keys = append(keys, "cgtn"+cgtn)
		}
	}
	// 台标库里常有去掉地名前缀的写法：北京卡酷少儿 -> 卡酷少儿。
	if runes := []rune(key); len(runes) > 4 && isHan(runes[0]) && isHan(runes[1]) {
		keys = append(keys, string(runes[2:]))
	}
	return keys
}

func isHan(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }

// cctvLogoKey 把 "cctv1综合" 这类键压成 "cctv1"，"cctv5+体育赛事" 压成
// "cctv5+"，"cctv4k超高清" 压成 "cctv4k"。不是 CCTV 编号频道时返回空串。
func cctvLogoKey(key string) string {
	rest, ok := strings.CutPrefix(key, "cctv")
	if !ok || rest == "" {
		return ""
	}
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 {
		return ""
	}
	out := "cctv" + rest[:i]
	if i < len(rest) {
		switch rest[i] {
		case '+':
			out += "+"
		case 'k':
			// 4K / 8K：只有后面不再是数字时才当成画质后缀（cctv4k、cctv8k）。
			if i+1 >= len(rest) || rest[i+1] < '0' || rest[i+1] > '9' {
				out += "k"
			}
		}
	}
	return out
}

// leadingHan 取开头连续的中文字符，"西语版" 取到 "西语"。
func leadingHan(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x4e00 || r > 0x9fff {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

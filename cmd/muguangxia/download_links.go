package main

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"zhangping/internal/pan"
)

// 链接识别：磁力、电驴、普通 http(s) 直链和网盘分享文本。
// 幕光匣自己解析网盘分享、下载磁力和网盘原文件，不依赖外部下载工具。

var (
	linkMagnetPattern = regexp.MustCompile(`(?i)magnet:\?xt=urn:btih:[A-Za-z0-9]+[^\s<>"']*`)
	linkEd2kPattern   = regexp.MustCompile(`(?i)ed2k://(?:\|file\||%7cfile%7c)[^\s<>"']+`)
	linkHTTPPattern   = regexp.MustCompile(`(?i)https?://[^\s<>"'，。；；！？、）】》」』”’]+`)
	linkCodePattern   = regexp.MustCompile(`(?i)(?:提取码|提取密码|访问码|密码|口令|passcode|password|pwd)\s*(?:为|是)?\s*[:：=]?\s*[【\[(（]?\s*([A-Za-z0-9]{1,12})`)
	linkCodeValid     = regexp.MustCompile(`^[A-Za-z0-9]{1,12}$`)
	linkPan123Host    = regexp.MustCompile(`^123\d+\.(?:com|cn)$`)
)

// linkCloudDomains 是能识别为网盘分享的域名；其中部分已内置原生解析，
// 其余会给出明确的「暂不支持直接解析」提示，而不是把链接交给别的软件。
var linkCloudDomains = []string{
	"pan.baidu.com", "yun.baidu.com",
	"pan.quark.cn", "drive.uc.cn", "quark.cn", "uc.cn",
	"alipan.com", "aliyundrive.com",
	"cloud.189.cn", "189.cn",
	"pan.xunlei.com", "xunlei.com",
	"115.com", "115cdn.com", "115sha1.com", "anxia.com",
	"123pan.com", "123pan.cn", "123684.com", "123865.com", "123912.com",
	"guangyapan.com",
	"yun.139.com", "caiyun.139.com", "139.com",
	"pan.wo.cn", "panservice.mail.wo.cn", "wo.cn",
	"weiyun.com", "jianguoyun.com",
	"pikpak.com", "mypikpak.com", "mypikpak.net",
	"ctfile.com", "ctfile.cn", "400gb.com", "545c.com", "pipipan.com",
	"feijipan.com", "ilanzou.com",
}

func isCloudShareHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	if strings.Contains(host, "lanzou") || linkPan123Host.MatchString(host) {
		return true
	}
	for _, domain := range linkCloudDomains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func trimLinkTail(s string) string {
	return strings.TrimRight(s, ".,;:!?)]}，。；：！？、）】》」』”’")
}

func extractMagnet(raw string) string {
	if m := linkMagnetPattern.FindString(raw); m != "" {
		return trimLinkTail(m)
	}
	return ""
}

func extractEd2k(raw string) string {
	if m := linkEd2kPattern.FindString(raw); m != "" {
		return trimLinkTail(m)
	}
	return ""
}

func isCodeQueryKey(key string) bool {
	switch strings.ToLower(key) {
	case "pwd", "password", "pass", "passcode":
		return true
	}
	return false
}

func codeFromURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	for key, values := range u.Query() {
		if !isCodeQueryKey(key) || len(values) == 0 {
			continue
		}
		if code := strings.TrimSpace(values[0]); linkCodeValid.MatchString(code) {
			return code
		}
	}
	return ""
}

func urlHasCodeQuery(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	for key := range u.Query() {
		if isCodeQueryKey(key) {
			return true
		}
	}
	return false
}

func codeFromText(text string) string {
	m := linkCodePattern.FindStringSubmatch(text)
	if len(m) < 2 {
		return ""
	}
	code := m[1]
	if !linkCodeValid.MatchString(code) {
		return ""
	}
	return code
}

// extractCloudShare 从一段分享文本里取出链接和提取码。
func extractCloudShare(raw string) (shareURL, pwd string, ok bool) {
	text := cleanUserURL(raw)
	if text == "" {
		return "", "", false
	}
	if ref, parsed := pan.ParseShareURL(text); parsed {
		shareURL = ref.RawURL
		if urlHasCodeQuery(shareURL) {
			return shareURL, "", true
		}
		pwd = strings.TrimSpace(ref.Passcode)
		if pwd == "" {
			outside := strings.Replace(text, shareURL, " ", 1)
			pwd = codeFromText(outside)
		}
		return shareURL, pwd, true
	}
	m := linkHTTPPattern.FindString(text)
	if m == "" {
		return "", "", false
	}
	shareURL = trimLinkTail(m)
	u, err := url.Parse(shareURL)
	if err != nil || u.Host == "" || !isCloudShareHost(u.Hostname()) {
		return "", "", false
	}
	if urlHasCodeQuery(shareURL) {
		return shareURL, "", true
	}
	outside := strings.Replace(text, m, " ", 1)
	pwd = codeFromText(outside)
	if pwd == "" {
		pwd = codeFromURL(u)
	}
	return shareURL, pwd, true
}

// cloudShareRef parses a share text into a native pan reference. Unsupported
// providers return a clear explanation instead of falling back to other apps.
func cloudShareRef(raw string) (pan.ShareRef, error) {
	ref, ok := pan.ParseShareURL(raw)
	if !ok {
		shareURL, _, extracted := extractCloudShare(raw)
		if !extracted {
			return pan.ShareRef{}, errors.New("没有识别到网盘分享链接")
		}
		ref, ok = pan.ParseShareURL(shareURL)
		if !ok {
			host := ""
			if u, err := url.Parse(shareURL); err == nil {
				host = u.Hostname()
			}
			if host != "" {
				return pan.ShareRef{}, fmt.Errorf("暂不支持直接解析 %s 的分享链接（当前已内置夸克、UC、阿里云盘、百度网盘、115网盘、PikPak）", host)
			}
			return pan.ShareRef{}, errors.New("暂不支持直接解析这个网盘分享链接（当前已内置夸克、UC、阿里云盘、百度网盘、115网盘、PikPak）")
		}
	}
	if !ref.Provider.Supported() {
		return pan.ShareRef{}, fmt.Errorf("暂不支持直接解析%s分享链接（当前已内置夸克、UC、阿里云盘、百度网盘、115网盘、PikPak）", ref.Provider.Label())
	}
	if ref.Passcode == "" {
		outside := strings.Replace(cleanUserURL(raw), ref.RawURL, " ", 1)
		if pwd := codeFromText(outside); pwd != "" {
			ref.Passcode = pwd
		}
	}
	return ref, nil
}

// magnetShortName returns a readable fallback name for a magnet task before
// its torrent metadata arrives.
func magnetShortName(magnet string) string {
	if h := btihOf(magnet); h != "" {
		if len(h) > 8 {
			h = h[:8]
		}
		return "磁力任务_" + h
	}
	return "磁力任务"
}
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// 英文站只认英文名：在 JtgFlix 这类站里拿中文片名搜，搜索结果一定是空的。
// 所以搜之前先把中文片名换成英文名，翻好再进站搜。译文按词缓存，同一个片名
// 只问一次，之后连网都不用。
const zhEnEndpoint = "https://api.mymemory.translated.net/get"

// zhEnJob 是一趟翻译的结果，翻完投回 zhEnCh，由 UI 线程接着往下搜。
type zhEnJob struct {
	kw  string
	en  string
	err string
}

var zhEnMemo = struct {
	mu sync.Mutex
	m  map[string]string
}{m: map[string]string{}}

// hasHanzi 说这串字里有没有汉字：有才需要翻，纯英文、数字、符号都放过。
func hasHanzi(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

func zhEnCached(kw string) (string, bool) {
	key := strings.TrimSpace(kw)
	zhEnMemo.mu.Lock()
	defer zhEnMemo.mu.Unlock()
	en, ok := zhEnMemo.m[key]
	return en, ok && en != ""
}

func zhEnRemember(kw, en string) {
	key, value := strings.TrimSpace(kw), strings.TrimSpace(en)
	zhEnMemo.mu.Lock()
	defer zhEnMemo.mu.Unlock()
	zhEnMemo.m[key] = value
}

// zhEnLookup 问 MyMemory 要一个英文译名。挑这个接口是因为它不要 key、能直连，
// 影视片名这种短句翻得够用；翻不出来就报错，不要硬塞一个原词回去。
func zhEnLookup(ctx context.Context, client *http.Client, kw string) (string, error) {
	q := url.Values{}
	q.Set("q", kw)
	q.Set("langpair", "zh-CN|en")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, zhEnEndpoint+"?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", webUserAgent)
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errors.New("翻译服务返回 " + res.Status)
	}
	var body struct {
		ResponseData struct {
			TranslatedText string `json:"translatedText"`
		} `json:"responseData"`
		ResponseStatus any `json:"responseStatus"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return "", err
	}
	en := strings.TrimSpace(body.ResponseData.TranslatedText)
	if en == "" {
		return "", errors.New("没有译名")
	}
	// 接口偶尔原样退回中文（词太长、或它不认），那不算翻成功。
	if hasHanzi(en) || strings.EqualFold(en, strings.TrimSpace(kw)) {
		return "", errors.New("没有英文译名")
	}
	return en, nil
}

// startZhEnTranslate 起一趟翻译。同一时刻只跑一趟：用户连着回车，也只会问
// 一次，不会把接口撞满。
func (a *app) startZhEnTranslate(kw, host string) {
	kw = strings.TrimSpace(kw)
	if kw == "" {
		return
	}
	if a.web.zhEnCh == nil {
		a.web.zhEnCh = make(chan zhEnJob, 4)
	}
	a.web.zhEnWait, a.web.zhEnHost, a.web.zhEnAt = kw, host, time.Now()
	ch := a.web.zhEnCh
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		client := &http.Client{Timeout: 8 * time.Second}
		en, err := zhEnLookup(ctx, client, kw)
		job := zhEnJob{kw: kw, en: en}
		if err != nil {
			job.err = err.Error()
		} else {
			zhEnRemember(kw, en)
		}
		select {
		case ch <- job:
		default:
		}
	}()
}

// drainZhEn 在 UI 线程上收翻译结果，翻好了就接着拿英文名去搜。放在每帧都会
// 跑的 drainPageStatus 里调用，所以不需要额外的定时器。
func (a *app) drainZhEn() {
	if a.web.zhEnCh == nil {
		return
	}
	for {
		select {
		case job := <-a.web.zhEnCh:
			if job.kw != a.web.zhEnWait {
				continue
			}
			a.web.zhEnWait, a.web.zhEnHost = "", ""
			if job.err != "" {
				a.setWebNotice("没能把「" + job.kw + "」翻成英文（" + job.err + "），换英文片名再搜一次")
				continue
			}
			a.webSiteSearchQuery(job.en, job.kw)
		default:
			return
		}
	}
}

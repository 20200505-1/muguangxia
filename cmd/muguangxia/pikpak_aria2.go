package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zhangping/internal/pan"
)

const pikPakAria2PollInterval = 1500 * time.Millisecond

type pikPakAriaRPCError struct {
	Code    int
	Message string
}

func (e *pikPakAriaRPCError) Error() string {
	return fmt.Sprintf("aria2 RPC 错误（%d）：%s", e.Code, e.Message)
}

var pikPakAriaHTTPClient = &http.Client{Timeout: 18 * time.Second}

func pikPakAria2FriendlyError(err error) string {
	if err == nil {
		return ""
	}
	var re *pikPakAriaRPCError
	if errors.As(err, &re) {
		msg := strings.ToLower(re.Message)
		if strings.Contains(msg, "unauthorized") || strings.Contains(msg, "token") || strings.Contains(msg, "secret") {
			return "aria2 RPC 密钥不正确，请检查密钥后重试"
		}
		return "aria2 返回错误：" + re.Message
	}
	return "无法连接 aria2（" + err.Error() + "）；请确认 aria2 已启动并开启 JSON-RPC 或 WebSocket RPC"
}

func validatePikPakAriaURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("请先填写 aria2 RPC 地址，例如 http://127.0.0.1:6800/jsonrpc")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("aria2 RPC 地址需要是 http:// 或 https:// 开头的完整地址，例如 http://127.0.0.1:6800/jsonrpc")
	}
	return nil
}

// pikPakAria2Call invokes one aria2 JSON-RPC method. When a secret is set it
// is passed as the first "token:..." parameter per aria2's RPC specification.
func pikPakAria2Call(ctx context.Context, cfg pikPakAriaConfig, method string, params []any, out any) error {
	if err := validatePikPakAriaURL(cfg.URL); err != nil {
		return err
	}
	callParams := make([]any, 0, len(params)+1)
	if strings.TrimSpace(cfg.Secret) != "" {
		callParams = append(callParams, "token:"+strings.TrimSpace(cfg.Secret))
	}
	callParams = append(callParams, params...)
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "muguangxia",
		"method":  method,
		"params":  callParams,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(cfg.URL), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := pikPakAriaHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var rpc struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil {
		return fmt.Errorf("响应不是有效的 aria2 JSON-RPC：%w", err)
	}
	if rpc.Error != nil {
		return &pikPakAriaRPCError{Code: rpc.Error.Code, Message: rpc.Error.Message}
	}
	if out != nil && len(rpc.Result) > 0 {
		if err := json.Unmarshal(rpc.Result, out); err != nil {
			return fmt.Errorf("aria2 响应解析失败：%w", err)
		}
	}
	return nil
}

func pikPakAria2AddURI(ctx context.Context, cfg pikPakAriaConfig, rawURL, outName string) (string, error) {
	headers := pan.PikPakCDNHeaders()
	options := map[string]any{
		"out":                       outName,
		"continue":                  "true",
		"max-connection-per-server": "16",
		"split":                     "16",
		"min-split-size":            "1M",
		"user-agent":                headers["User-Agent"],
		"referer":                   headers["Referer"],
		"header":                    []string{"User-Agent: " + headers["User-Agent"], "Referer: " + headers["Referer"]},
	}
	if cfg.Proxy != "" {
		options["all-proxy"] = cfg.Proxy
	}
	if cfg.Dir != "" {
		options["dir"] = cfg.Dir
	}
	var gid string
	if err := pikPakAria2Call(ctx, cfg, "aria2.addUri", []any{[]string{rawURL}, options}, &gid); err != nil {
		return "", err
	}
	if strings.TrimSpace(gid) == "" {
		return "", errors.New("aria2 没有返回任务 GID")
	}
	return gid, nil
}

type pikPakAriaTellStatus struct {
	GID             string `json:"gid"`
	Status          string `json:"status"`
	TotalLength     string `json:"totalLength"`
	CompletedLength string `json:"completedLength"`
	DownloadSpeed   string `json:"downloadSpeed"`
	ErrorMessage    string `json:"errorMessage"`
}

func parseAriaInt64(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int64(r-'0')
	}
	return n
}

func pikPakAria2TellStatus(ctx context.Context, cfg pikPakAriaConfig, gid string) (pikPakAriaTellStatus, error) {
	var st pikPakAriaTellStatus
	keys := []string{"gid", "status", "totalLength", "completedLength", "downloadSpeed", "errorMessage"}
	err := pikPakAria2Call(ctx, cfg, "aria2.tellStatus", []any{gid, keys}, &st)
	return st, err
}

func (a *app) addPikPakAriaTasks(tasks []pikPakAriaTask) {
	if len(tasks) == 0 {
		return
	}
	a.pikPak.aria2Mu.Lock()
	defer a.pikPak.aria2Mu.Unlock()
	merged := make([]pikPakAriaTask, 0, len(tasks)+len(a.pikPak.aria2Tasks))
	merged = append(merged, tasks...)
	merged = append(merged, a.pikPak.aria2Tasks...)
	if len(merged) > pikPakAriaTaskCap {
		merged = merged[:pikPakAriaTaskCap]
	}
	a.pikPak.aria2Tasks = merged
}

func (a *app) pikPakAria2Snapshot() ([]pikPakAriaTask, bool) {
	a.pikPak.aria2Mu.Lock()
	defer a.pikPak.aria2Mu.Unlock()
	return append([]pikPakAriaTask(nil), a.pikPak.aria2Tasks...), a.pikPak.aria2Polling
}

func pikPakAriaHasActive(tasks []pikPakAriaTask) bool {
	for _, t := range tasks {
		switch t.Status {
		case "active", "waiting", "paused", "":
			return true
		}
	}
	return false
}

func (a *app) stopPikPakAria2Poll() {
	a.pikPak.aria2Mu.Lock()
	cancel := a.pikPak.aria2PollCancel
	a.pikPak.aria2PollCancel = nil
	a.pikPak.aria2PollGen++
	a.pikPak.aria2Polling = false
	a.pikPak.aria2Mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *app) ensurePikPakAria2Poll(cfg pikPakAriaConfig, restart bool) {
	a.pikPak.aria2Mu.Lock()
	if a.closed {
		a.pikPak.aria2Mu.Unlock()
		return
	}
	if a.pikPak.aria2Polling {
		if !restart {
			a.pikPak.aria2Mu.Unlock()
			return
		}
		if cancel := a.pikPak.aria2PollCancel; cancel != nil {
			cancel()
		}
	}
	if !pikPakAriaHasActive(a.pikPak.aria2Tasks) {
		a.pikPak.aria2Polling = false
		a.pikPak.aria2PollCancel = nil
		a.pikPak.aria2Mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.pikPak.aria2PollGen++
	gen := a.pikPak.aria2PollGen
	a.pikPak.aria2Polling = true
	a.pikPak.aria2PollCancel = cancel
	a.pikPak.aria2Mu.Unlock()
	go a.pikPakAria2PollLoop(ctx, gen, cfg)
}

type pikPakAriaUpdate struct {
	GID      string
	Status   string
	Total    int64
	Done     int64
	Speed    int64
	Err      string
	NotFound bool
}

func (a *app) pikPakAria2PollLoop(ctx context.Context, gen int, cfg pikPakAriaConfig) {
	ticker := time.NewTicker(pikPakAria2PollInterval)
	defer ticker.Stop()
	finish := func() {
		a.pikPak.aria2Mu.Lock()
		if a.pikPak.aria2PollGen == gen {
			a.pikPak.aria2Polling = false
			a.pikPak.aria2PollCancel = nil
		}
		a.pikPak.aria2Mu.Unlock()
	}
	defer finish()
	for {
		if ctx.Err() != nil {
			return
		}
		gids := func() []string {
			a.pikPak.aria2Mu.Lock()
			defer a.pikPak.aria2Mu.Unlock()
			out := make([]string, 0, len(a.pikPak.aria2Tasks))
			for _, t := range a.pikPak.aria2Tasks {
				if t.GID == "" {
					continue
				}
				switch t.Status {
				case "active", "waiting", "paused", "":
					out = append(out, t.GID)
				}
			}
			return out
		}()
		if len(gids) == 0 {
			return
		}
		updates := make([]pikPakAriaUpdate, 0, len(gids))
		pollErr := ""
		for _, gid := range gids {
			if ctx.Err() != nil {
				return
			}
			callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			st, err := pikPakAria2TellStatus(callCtx, cfg, gid)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				var re *pikPakAriaRPCError
				if errors.As(err, &re) && strings.Contains(strings.ToLower(re.Message), "not found") {
					updates = append(updates, pikPakAriaUpdate{GID: gid, Status: "error", Err: "aria2 中找不到该任务", NotFound: true})
					continue
				}
				pollErr = pikPakAria2FriendlyError(err)
				break
			}
			status := strings.TrimSpace(st.Status)
			if status == "removed" {
				status = "removed"
			}
			updates = append(updates, pikPakAriaUpdate{
				GID:    gid,
				Status: status,
				Total:  parseAriaInt64(st.TotalLength),
				Done:   parseAriaInt64(st.CompletedLength),
				Speed:  parseAriaInt64(st.DownloadSpeed),
				Err:    strings.TrimSpace(st.ErrorMessage),
			})
		}
		a.applyPikPakAria2Updates(gen, updates, pollErr)
		if pollErr != "" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *app) applyPikPakAria2Updates(gen int, updates []pikPakAriaUpdate, pollErr string) {
	apply := func() {
		a.pikPak.aria2Mu.Lock()
		defer a.pikPak.aria2Mu.Unlock()
		if a.pikPak.aria2PollGen != gen {
			return
		}
		for _, u := range updates {
			for i := range a.pikPak.aria2Tasks {
				t := &a.pikPak.aria2Tasks[i]
				if t.GID != u.GID {
					continue
				}
				if u.NotFound {
					t.Status = "error"
					t.Err = u.Err
					t.Speed = 0
					break
				}
				t.Status = u.Status
				t.Total = u.Total
				t.Done = u.Done
				t.Speed = u.Speed
				t.Err = u.Err
				break
			}
		}
		if pollErr != "" {
			a.pikPak.aria2Err = pollErr
		} else {
			a.pikPak.aria2Err = ""
		}
	}
	if a.dispatch != nil {
		a.dispatch(apply)
	} else {
		apply()
	}
}

// pikPakPushAria2 resolves links for all actionable filtered files and pushes
// them to the user's aria2 JSON-RPC endpoint with PikPak CDN headers.
func (a *app) pikPakPushAria2() {
	session := a.pikPak.session
	if session == nil {
		return
	}
	cfg := a.pikPakAria2ConfigSnapshot()
	if err := validatePikPakAriaURL(cfg.URL); err != nil {
		a.pikPak.aria2Err = err.Error()
		a.pikPak.aria2Notice = ""
		return
	}
	files, skipped := a.pikPakActionableFiles()
	if len(files) == 0 {
		a.pikPak.aria2Err = "当前筛选条件下没有可推送到 aria2 的文件；非媒体文件需要登录 PikPak 且小于 100 MB"
		a.pikPak.aria2Notice = ""
		return
	}
	if len(files) > pikPakBatchLinkCap {
		a.pikPak.aria2Err = fmt.Sprintf("当前筛选出 %d 个文件，一次最多推送 %d 个；请用扩展名筛选缩小范围", len(files), pikPakBatchLinkCap)
		a.pikPak.aria2Notice = ""
		return
	}
	if a.pikPak.aria2Pushing || a.running(jobPikPakAria2) {
		return
	}
	a.savePikPakPrefs()
	a.pikPak.aria2Err = ""
	a.pikPak.aria2Pushing = true
	a.pikPak.aria2Notice = "正在连接 aria2 并准备任务…"
	prefer := a.pikPak.preferTranscoding
	dispatch := a.dispatch
	a.run(jobPikPakAria2, "推送 PikPak 到 aria2", func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
		defer cancel()
		if err := pikPakAria2Call(cctx, cfg, "aria2.getVersion", nil, nil); err != nil {
			return jobResult{}, errors.New(pikPakAria2FriendlyError(err))
		}
		used := map[string]int{}
		tasks := make([]pikPakAriaTask, 0, len(files))
		failures := make([]string, 0)
		lastReport := time.Time{}
		for i, e := range files {
			if err := cctx.Err(); err != nil {
				return jobResult{}, err
			}
			if time.Since(lastReport) >= 350*time.Millisecond && dispatch != nil {
				lastReport = time.Now()
				msg := fmt.Sprintf("正在解析并推送（%d / %d）：%s", i, len(files), e.Name)
				dispatch(func() {
					if !a.closed && a.pikPak.open {
						a.pikPak.aria2Notice = msg
					}
				})
			}
			oneCtx, oneCancel := context.WithTimeout(cctx, 60*time.Second)
			link, err := session.ResolveDirectLink(oneCtx, e, prefer)
			oneCancel()
			if err != nil {
				failures = append(failures, e.Name+"："+err.Error())
				continue
			}
			outName := uniquePikPakOutName(e.Name, used)
			oneCtx, oneCancel = context.WithTimeout(cctx, 20*time.Second)
			gid, err := pikPakAria2AddURI(oneCtx, cfg, link.URL, outName)
			oneCancel()
			if err != nil {
				failures = append(failures, e.Name+"："+pikPakAria2FriendlyError(err))
				continue
			}
			tasks = append(tasks, pikPakAriaTask{GID: gid, Name: e.Name, Status: "active"})
			if err := sleepCtx(cctx, 150*time.Millisecond); err != nil {
				return jobResult{}, err
			}
		}
		if len(tasks) == 0 {
			return jobResult{}, errors.New("没有任务推送成功：" + firstNonEmpty(strings.Join(failures, "；"), "请检查 aria2 设置"))
		}
		return jobResult{apply: func() {
			a.pikPak.aria2Pushing = false
			a.addPikPakAriaTasks(tasks)
			notice := fmt.Sprintf("已推送 %d 个任务到 aria2", len(tasks))
			if len(failures) > 0 {
				notice += fmt.Sprintf("；%d 个失败（%s）", len(failures), failures[0])
			}
			if skipped > 0 {
				notice += fmt.Sprintf("；跳过 %d 个受限文件", skipped)
			}
			a.pikPak.aria2Notice = notice
			a.pikPak.aria2Err = ""
			a.ensurePikPakAria2Poll(cfg, true)
		}}, nil
	}, func(err error) {
		a.pikPak.aria2Pushing = false
		a.pikPak.aria2Notice = ""
		a.pikPak.aria2Err = err.Error()
	})
}

func (a *app) refreshPikPakAria2() {
	tasks, _ := a.pikPakAria2Snapshot()
	if len(tasks) == 0 {
		a.pikPak.aria2Notice = "还没有 aria2 任务，先点「推送 aria2」"
		return
	}
	if !pikPakAriaHasActive(tasks) {
		a.pikPak.aria2Notice = "所有 aria2 任务都已结束"
		return
	}
	a.pikPak.aria2Err = ""
	a.pikPak.aria2Notice = "正在刷新 aria2 任务状态…"
	a.ensurePikPakAria2Poll(a.pikPakAria2ConfigSnapshot(), true)
}

func (a *app) clearPikPakAria2Done() {
	a.pikPak.aria2Mu.Lock()
	kept := make([]pikPakAriaTask, 0, len(a.pikPak.aria2Tasks))
	removedN := 0
	for _, t := range a.pikPak.aria2Tasks {
		switch t.Status {
		case "active", "waiting", "paused", "":
			kept = append(kept, t)
		default:
			removedN++
		}
	}
	a.pikPak.aria2Tasks = kept
	activeLeft := pikPakAriaHasActive(kept)
	a.pikPak.aria2Mu.Unlock()
	if !activeLeft {
		a.stopPikPakAria2Poll()
	}
	if removedN > 0 {
		a.pikPak.aria2Notice = fmt.Sprintf("已清理 %d 个已结束的 aria2 任务", removedN)
	} else {
		a.pikPak.aria2Notice = "没有已结束的 aria2 任务"
	}
}

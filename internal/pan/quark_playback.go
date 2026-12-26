package pan

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"zhangping/internal/httpx"
)

// Quark's PC client exposes a "fast transfer" (快传) conversation where files
// can be sent as messages. Playback links acquired through this conversation
// (send message -> acquire_dl_token -> file/download with token) return the
// original file URL, including 4K sources, without going through the personal
// cloud drive's play/transcode endpoint.
const (
	quarkPCConversationID   = "3000008641494773"
	quarkPCConversationType = 3
	quarkSocialQuery        = "pr=ucpro&fr=pc&sys=win32&ve=3.19.0"
	quarkDownloadQuery      = "pr=ucpro&fr=pc&sys=win32&ve=3.23.2"
	quarkFastMaxDataBytes   = 2 << 20
	quarkFastMaxTokenBytes  = 32768
)

// resolveQuarkFastPlayback mirrors Wenxi's QuarkPlaybackSource: put the file
// into the PC fast-transfer conversation, acquire a download token for that
// message, then request the original file download URL with the token.
func (c *quarkClient) resolveQuarkFastPlayback(ctx context.Context, fid, filename string) (string, map[string]string, error) {
	if c.provider != ProviderQuark || strings.TrimSpace(c.socialBase) == "" {
		return "", nil, errors.New("当前网盘不支持夸克快传播放")
	}
	cookie, err := c.cookie()
	if err != nil {
		return "", nil, err
	}
	fid = strings.TrimSpace(fid)
	if fid == "" {
		return "", nil, errors.New("夸克快传播放缺少文件 ID")
	}
	name := strings.TrimSpace(filename)
	if name == "" {
		name = fid
	}

	localID := quarkLocalMessageID()
	batchBody := map[string]any{
		"conversations": []map[string]any{{
			"merge_file":        0,
			"conversation_id":   quarkPCConversationID,
			"conversation_type": quarkPCConversationType,
			"file_list": []map[string]any{{
				"fid":     fid,
				"content": name,
				"client_extra": map[string]any{
					"group_id":     localID,
					"device_model": "Administrator",
					"local_msg_id": localID,
				},
			}},
		}},
		"return_msg_as_list": 1,
	}
	batchRaw, err := c.quarkPostEnvelope(ctx,
		c.socialBase+"/chat/conv/msg/batch_send?"+quarkSocialQuery,
		batchBody, cookie)
	if err != nil {
		return "", nil, fmt.Errorf("快传发送文件失败：%w", err)
	}
	msgID, conversationID, conversationType, err := quarkPickFastMessage(batchRaw, fid)
	if err != nil {
		return "", nil, err
	}

	token, err := c.quarkAcquireFastToken(ctx, cookie, conversationID, conversationType, msgID)
	if err != nil {
		var authErr *AuthRequiredError
		if errors.As(err, &authErr) || conversationID == quarkPCConversationID {
			return "", nil, err
		}
		// The message may live in a different conversation object; retry the
		// token request against the fixed PC conversation once, matching the
		// reference implementation's fallback.
		token, err = c.quarkAcquireFastToken(ctx, cookie, quarkPCConversationID, quarkPCConversationType, msgID)
		if err != nil {
			return "", nil, err
		}
	}

	downloadBody := map[string]any{
		"fids":            []string{fid},
		"speedup_session": "",
		"token":           token,
	}
	downloadRaw, err := c.quarkPostEnvelope(ctx,
		c.baseURL+"/file/download?"+quarkDownloadQuery,
		downloadBody, cookie)
	if err != nil {
		return "", nil, fmt.Errorf("快传获取原画地址失败：%w", err)
	}
	dlURL, err := quarkPickFastDownloadURL(downloadRaw, fid)
	if err != nil {
		return "", nil, err
	}
	headers := map[string]string{
		"User-Agent": c.ua,
		"Referer":    c.referer,
		"Origin":     strings.TrimRight(c.referer, "/"),
		"Cookie":     cookie,
	}
	return dlURL, headers, nil
}

func (c *quarkClient) quarkAcquireFastToken(ctx context.Context, cookie, conversationID string, conversationType int, msgID string) (string, error) {
	if strings.TrimSpace(conversationID) == "" {
		conversationID = quarkPCConversationID
	}
	if conversationType == 0 {
		conversationType = quarkPCConversationType
	}
	body := map[string]any{
		"conversation_id":   conversationID,
		"conversation_type": conversationType,
		"msg_id":            msgID,
	}
	raw, err := c.quarkPostEnvelope(ctx,
		c.socialBase+"/chat/conv/file/acquire_dl_token?"+quarkSocialQuery,
		body, cookie)
	if err != nil {
		return "", fmt.Errorf("快传获取下载令牌失败：%w", err)
	}
	token, ok := quarkPickToken(raw)
	if !ok {
		return "", errors.New("快传接口未返回有效的下载令牌")
	}
	return token, nil
}

// quarkPostEnvelope performs a JSON POST against a Quark endpoint that
// already carries its full query string and unwraps the standard envelope.
func (c *quarkClient) quarkPostEnvelope(ctx context.Context, endpoint string, body any, cookie string) (json.RawMessage, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Referer", c.referer)
	req.Header.Set("Origin", strings.TrimRight(c.referer, "/"))
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	raw, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, quarkFastMaxDataBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &AuthRequiredError{
			Provider: c.provider,
			Reason:   fmt.Sprintf("%s登录状态无效或已过期（HTTP %d），请重新登录", c.provider.Label(), resp.StatusCode),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Message != "" {
			return nil, fmt.Errorf("%s接口返回错误（HTTP %d / %d）：%s", c.provider.Label(), resp.StatusCode, apiErr.Code, apiErr.Message)
		}
		return nil, fmt.Errorf("%s接口返回 HTTP %d", c.provider.Label(), resp.StatusCode)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("解析%s响应失败：响应为空", c.provider.Label())
	}
	if trimmed[0] == '[' {
		return trimmed, nil
	}
	var envelope struct {
		Status  int             `json:"status"`
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil, fmt.Errorf("解析%s响应失败：%w", c.provider.Label(), err)
	}
	if envelope.Status == 401 || envelope.Code == 31001 || envelope.Code == 31002 || envelope.Code == 41008 {
		msg := strings.TrimSpace(envelope.Message)
		if msg == "" {
			if envelope.Code != 0 {
				msg = fmt.Sprintf("错误码 %d", envelope.Code)
			} else {
				msg = "登录状态无效"
			}
		}
		return nil, &AuthRequiredError{
			Provider: c.provider,
			Reason:   fmt.Sprintf("%s登录状态已失效（%s），请重新登录", c.provider.Label(), msg),
		}
	}
	if envelope.Code != 0 || (envelope.Status != 0 && envelope.Status != 200) {
		msg := strings.TrimSpace(envelope.Message)
		if msg == "" {
			if envelope.Code != 0 {
				msg = fmt.Sprintf("错误码 %d", envelope.Code)
			} else {
				msg = fmt.Sprintf("状态码 %d", envelope.Status)
			}
		}
		return nil, fmt.Errorf("%s返回错误：%s", c.provider.Label(), msg)
	}
	if len(envelope.Data) == 0 || string(bytes.TrimSpace(envelope.Data)) == "null" {
		return nil, nil
	}
	return envelope.Data, nil
}

func quarkLocalMessageID() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	suffix := int64(0)
	if err == nil && n != nil {
		suffix = n.Int64()
	}
	return fmt.Sprintf("%d%06d", time.Now().UnixMilli(), suffix)
}

func quarkPickFastMessage(raw json.RawMessage, fid string) (msgID, conversationID string, conversationType int, err error) {
	root, _ := quarkDecodeAny(raw)
	items := quarkMessageCandidates(root, 0)
	if len(items) == 0 {
		return "", "", 0, errors.New("夸克快传接口未返回消息列表")
	}
	var picked map[string]any
	for _, item := range items {
		ids := quarkCollectIdentifiers(item, "fid", "file_id")
		if len(ids) == 1 && ids[fid] {
			picked = item
			break
		}
	}
	if picked == nil && len(items) == 1 && len(quarkCollectIdentifiers(items[0], "fid", "file_id")) == 0 {
		// A lone message without a fid is accepted, mirroring the reference
		// client's single-item fallback.
		picked = items[0]
	}
	if picked == nil || !quarkMessageUsable(picked) {
		return "", "", 0, errors.New("夸克快传消息列表中没有找到目标文件")
	}

	msgID = quarkFirstIdentifier(picked, "store_msg_id", "msg_id", "id")
	if msgID == "" {
		return "", "", 0, errors.New("夸克快传消息缺少消息 ID")
	}
	conversationID = quarkFirstIdentifier(picked, "conversation_id")
	if conversationID == "" {
		// The conversation id usually sits next to send_msg_list in the data.
		if m, ok := quarkAsObject(root); ok {
			conversationID = quarkFirstIdentifier(m, "conversation_id")
		}
	}
	if conversationID == "" {
		conversationID = quarkPCConversationID
	}
	conversationType = quarkIntField(picked, "conversation_type")
	if conversationType == 0 {
		if m, ok := quarkAsObject(root); ok {
			conversationType = quarkIntField(m, "conversation_type")
		}
	}
	if conversationType == 0 {
		conversationType = quarkPCConversationType
	}
	if conversationType != quarkPCConversationType {
		return "", "", 0, fmt.Errorf("夸克快传消息会话类型不支持（%d）", conversationType)
	}
	return msgID, conversationID, conversationType, nil
}

func quarkMessageUsable(m map[string]any) bool {
	if len(m) == 0 {
		return false
	}
	if fixed, ok := m["fixed"]; ok {
		if b, ok := fixed.(bool); ok && b {
			return false
		}
	}
	return true
}

func quarkMessageCandidates(v any, depth int) []map[string]any {
	if depth > 4 || v == nil {
		return nil
	}
	v = quarkDecodeLoose(v)
	switch t := v.(type) {
	case []any:
		var out []map[string]any
		for _, item := range t {
			out = append(out, quarkMessageCandidates(item, depth+1)...)
		}
		return out
	case map[string]any:
		for _, key := range []string{"send_msg_list", "msg_list", "messages", "list"} {
			if list, ok := t[key]; ok {
				if cand := quarkMessageCandidates(list, depth+1); len(cand) > 0 {
					return cand
				}
			}
		}
		// Some responses wrap the list once more in a single-key object.
		if data, ok := t["data"]; ok {
			if cand := quarkMessageCandidates(data, depth+1); len(cand) > 0 {
				return cand
			}
		}
		if _, hasID := quarkFieldValue(t, "store_msg_id"); hasID {
			return []map[string]any{t}
		}
		if _, hasID := quarkFieldValue(t, "msg_id"); hasID {
			return []map[string]any{t}
		}
		if _, hasFID := quarkFieldValue(t, "fid"); hasFID {
			return []map[string]any{t}
		}
		if _, hasFile := quarkFieldValue(t, "file"); hasFile {
			return []map[string]any{t}
		}
	}
	return nil
}

func quarkPickToken(raw json.RawMessage) (string, bool) {
	root, _ := quarkDecodeAny(raw)
	if s, ok := quarkTokenFromValue(root, 0); ok {
		return s, true
	}
	return "", false
}

func quarkTokenFromValue(v any, depth int) (string, bool) {
	if depth > 4 || v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		decoded := quarkDecodeLoose(s)
		if m, ok := decoded.(map[string]any); ok {
			return quarkTokenFromValue(m, depth+1)
		}
		return quarkValidateToken(s)
	}
	switch t := v.(type) {
	case map[string]any:
		for _, key := range []string{"token", "dl_token", "download_token"} {
			if val, ok := t[key]; ok {
				if s, ok := quarkTokenFromValue(val, depth+1); ok {
					return s, true
				}
			}
		}
		for _, key := range []string{"data", "result"} {
			if val, ok := t[key]; ok {
				if s, ok := quarkTokenFromValue(val, depth+1); ok {
					return s, true
				}
			}
		}
	case []any:
		// Token responses are normally objects; ignore lists.
	}
	return "", false
}

func quarkValidateToken(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > quarkFastMaxTokenBytes {
		return "", false
	}
	switch strings.ToLower(s) {
	case "null", "none", "undefined", "false", "true":
		return "", false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
}

func quarkPickFastDownloadURL(raw json.RawMessage, fid string) (string, error) {
	root, _ := quarkDecodeAny(raw)
	items := quarkDownloadCandidates(root, 0)
	if len(items) == 0 {
		return "", errors.New("夸克快传下载接口未返回下载地址")
	}
	var picked map[string]any
	for _, item := range items {
		ids := quarkCollectIdentifiers(item, "fid", "file_id")
		if len(ids) == 1 && ids[fid] {
			picked = item
			break
		}
	}
	if picked == nil && len(items) == 1 {
		ids := quarkCollectIdentifiers(items[0], "fid", "file_id")
		if len(ids) == 0 || ids[fid] {
			picked = items[0]
		}
	}
	if picked == nil {
		return "", errors.New("夸克快传下载结果中没有找到目标文件")
	}
	for _, key := range []string{"download_url", "url", "downloadUrl"} {
		if val, ok := quarkFieldValue(picked, key); ok {
			if s, ok := val.(string); ok {
				if u, ok := quarkValidateStreamURL(s); ok {
					return u, nil
				}
			}
		}
	}
	return "", errors.New("夸克快传返回的下载地址无效")
}

func quarkDownloadCandidates(v any, depth int) []map[string]any {
	if depth > 4 || v == nil {
		return nil
	}
	v = quarkDecodeLoose(v)
	switch t := v.(type) {
	case []any:
		var out []map[string]any
		for _, item := range t {
			out = append(out, quarkDownloadCandidates(item, depth+1)...)
		}
		return out
	case map[string]any:
		if _, ok := quarkFieldValue(t, "download_url"); ok {
			return []map[string]any{t}
		}
		if _, ok := quarkFieldValue(t, "url"); ok {
			return []map[string]any{t}
		}
		for _, key := range []string{"list", "files", "items", "data", "result"} {
			if val, ok := t[key]; ok {
				if cand := quarkDownloadCandidates(val, depth+1); len(cand) > 0 {
					return cand
				}
			}
		}
	}
	return nil
}

func quarkValidateStreamURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 8192 {
		return "", false
	}
	switch strings.ToLower(s) {
	case "null", "none", "undefined":
		return "", false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	return s, true
}

func quarkDecodeAny(raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("empty json")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func quarkDecodeLoose(v any) any {
	for depth := 0; depth < 2; depth++ {
		s, ok := v.(string)
		if !ok {
			return v
		}
		t := strings.TrimSpace(s)
		if len(t) < 2 || (t[0] != '{' && t[0] != '[') {
			return v
		}
		var out any
		dec := json.NewDecoder(strings.NewReader(t))
		dec.UseNumber()
		if err := dec.Decode(&out); err != nil {
			return v
		}
		v = out
	}
	return v
}

func quarkAsObject(v any) (map[string]any, bool) {
	v = quarkDecodeLoose(v)
	m, ok := v.(map[string]any)
	return m, ok
}

func quarkFieldValue(m map[string]any, key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	if val, ok := m[key]; ok {
		return val, true
	}
	if file, ok := m["file"]; ok {
		if fm, ok := quarkAsObject(file); ok {
			if val, ok := fm[key]; ok {
				return val, true
			}
		}
	}
	if extra, ok := m["extra"]; ok {
		if em, ok := quarkAsObject(extra); ok {
			if custom, ok := em["custom_extra"]; ok {
				if cm, ok := quarkAsObject(custom); ok {
					if val, ok := cm[key]; ok {
						return val, true
					}
					if file, ok := cm["file"]; ok {
						if fm, ok := quarkAsObject(file); ok {
							if val, ok := fm[key]; ok {
								return val, true
							}
						}
					}
				}
			}
		}
	}
	return nil, false
}

func quarkIdentifierString(v any) string {
	switch t := v.(type) {
	case string:
		s := strings.TrimSpace(t)
		if s == "" || len(s) > 256 || strings.ContainsAny(s, "\r\n\t") {
			return ""
		}
		switch strings.ToLower(s) {
		case "0", "null", "none", "undefined":
			return ""
		}
		return s
	case json.Number:
		return quarkIdentifierString(string(t))
	case float64:
		if t == 0 || math.IsNaN(t) || math.IsInf(t, 0) || t != math.Trunc(t) {
			return ""
		}
		return strconv.FormatInt(int64(t), 10)
	case int:
		if t == 0 {
			return ""
		}
		return strconv.Itoa(t)
	case int64:
		if t == 0 {
			return ""
		}
		return strconv.FormatInt(t, 10)
	default:
		return ""
	}
}

func quarkFirstIdentifier(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if val, ok := quarkFieldValue(m, key); ok {
			if s := quarkIdentifierString(val); s != "" {
				return s
			}
		}
	}
	return ""
}

func quarkIntField(m map[string]any, key string) int {
	if val, ok := quarkFieldValue(m, key); ok {
		switch t := val.(type) {
		case json.Number:
			if n, err := t.Int64(); err == nil {
				return int(n)
			}
		case float64:
			return int(t)
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
				return n
			}
		}
	}
	return 0
}

func quarkCollectIdentifiers(m map[string]any, keys ...string) map[string]bool {
	out := map[string]bool{}
	var walk func(any, int)
	walk = func(v any, depth int) {
		if depth > 4 || v == nil {
			return
		}
		v = quarkDecodeLoose(v)
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		for k, val := range obj {
			lower := strings.ToLower(k)
			matched := false
			for _, wanted := range keys {
				if lower == wanted {
					matched = true
					break
				}
			}
			if matched {
				if s := quarkIdentifierString(val); s != "" {
					out[s] = true
				}
				continue
			}
			switch val.(type) {
			case map[string]any, []any, string:
				walk(val, depth+1)
			}
		}
	}
	walk(m, 0)
	return out
}

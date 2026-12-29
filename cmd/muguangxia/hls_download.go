package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HLS downloads resolve the playlist, fetch its segments (decrypting AES-128
// ones), and merge them in order into one file. Segments are kept in a ".parts"
// folder next to the final file, so 继续 resumes where 暂停 stopped.

func isHLSURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Path), ".m3u8")
}

type hlsKey struct {
	Method string
	URI    string
	IV     []byte
}

type hlsSegment struct {
	URL    string
	Key    *hlsKey
	Length int64
	Offset int64
}

type hlsPlaylist struct {
	Init     *hlsSegment
	Segments []hlsSegment
	VOD      bool
}

func resolveHLSURL(base, ref string) string {
	if ref == "" {
		return ""
	}
	if parsed, err := url.Parse(ref); err == nil && parsed.IsAbs() {
		return ref
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return ref
	}
	refURL, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return baseURL.ResolveReference(refURL).String()
}

// hlsAttr returns the value of a quoted or bare attribute in a tag.
func hlsAttr(tag, name string) string {
	marker := name + "="
	if i := strings.Index(tag, marker); i >= 0 {
		rest := tag[i+len(marker):]
		if strings.HasPrefix(rest, `"`) {
			if end := strings.Index(rest[1:], `"`); end >= 0 {
				return rest[1 : end+1]
			}
		}
		if end := strings.IndexAny(rest, ","); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func parseHLSKey(base, tag string) *hlsKey {
	key := &hlsKey{Method: hlsAttr(tag, "METHOD")}
	if key.Method == "" || strings.EqualFold(key.Method, "NONE") {
		return nil
	}
	key.URI = resolveHLSURL(base, hlsAttr(tag, "URI"))
	if iv := hlsAttr(tag, "IV"); strings.HasPrefix(strings.ToLower(iv), "0x") {
		if decoded, err := hex.DecodeString(iv[2:]); err == nil {
			key.IV = decoded
		}
	}
	return key
}

// parseHLSPlaylist reads a media playlist. A master playlist returns
// errHLSMaster so the caller can pick a variant first.
var errHLSMaster = errors.New("hls: master playlist")

func parseHLSPlaylist(base string, body []byte) (hlsPlaylist, error) {
	var pl hlsPlaylist
	var key *hlsKey
	var rangeLen, rangeOffset int64
	lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			return hlsPlaylist{}, errHLSMaster
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			key = parseHLSKey(base, line)
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			if uri := hlsAttr(line, "URI"); uri != "" {
				pl.Init = &hlsSegment{URL: resolveHLSURL(base, uri), Key: key}
			}
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			spec := strings.TrimPrefix(line, "#EXT-X-BYTERANGE:")
			if i := strings.Index(spec, "@"); i >= 0 {
				rangeLen, _ = strconv.ParseInt(spec[:i], 10, 64)
				rangeOffset, _ = strconv.ParseInt(spec[i+1:], 10, 64)
			} else {
				rangeLen, _ = strconv.ParseInt(spec, 10, 64)
			}
		case strings.HasPrefix(line, "#EXT-X-ENDLIST"):
			pl.VOD = true
		case strings.HasPrefix(line, "#"):
			// Other tags do not affect downloading.
		default:
			pl.Segments = append(pl.Segments, hlsSegment{
				URL:    resolveHLSURL(base, line),
				Key:    key,
				Length: rangeLen,
				Offset: rangeOffset,
			})
			rangeLen, rangeOffset = 0, 0
		}
	}
	return pl, nil
}

// parseHLSVariants lists a master playlist's variants, best bandwidth first.
func parseHLSVariants(base string, body []byte) []string {
	type variant struct {
		url       string
		bandwidth int
	}
	var variants []variant
	lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	bandwidth := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			value := hlsAttr(line, "BANDWIDTH")
			bandwidth, _ = strconv.Atoi(value)
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		variants = append(variants, variant{url: resolveHLSURL(base, line), bandwidth: bandwidth})
		bandwidth = 0
	}
	sort.SliceStable(variants, func(i, j int) bool { return variants[i].bandwidth > variants[j].bandwidth })
	urls := make([]string, 0, len(variants))
	for _, item := range variants {
		urls = append(urls, item.url)
	}
	return urls
}

func hlsFileExtension(pl hlsPlaylist) string {
	if pl.Init != nil {
		return ".mp4"
	}
	for _, segment := range pl.Segments {
		u, err := url.Parse(segment.URL)
		if err != nil {
			continue
		}
		switch strings.ToLower(path.Ext(u.Path)) {
		case ".ts":
			return ".ts"
		case ".m4s", ".mp4":
			return ".mp4"
		}
	}
	return ".ts"
}

func (a *app) getHLSText(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("读取播放列表失败：HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	return body, nil
}

func (a *app) fetchHLS(ctx context.Context, task *downloadTask) error {
	body, err := a.getHLSText(ctx, task.URL)
	if err != nil {
		return err
	}
	playlistURL := task.URL
	if bytes.Contains(body, []byte("#EXT-X-STREAM-INF")) {
		variants := parseHLSVariants(playlistURL, body)
		if len(variants) == 0 {
			return errors.New("HLS 主列表里没有可下载的清晰度")
		}
		playlistURL = variants[0]
		if body, err = a.getHLSText(ctx, playlistURL); err != nil {
			return err
		}
	}
	pl, err := parseHLSPlaylist(playlistURL, body)
	if err != nil {
		return err
	}
	if !pl.VOD {
		return errors.New("这是直播流（列表没有结束标记），不支持下载")
	}
	if len(pl.Segments) == 0 {
		return errors.New("播放列表里没有分片")
	}

	base := strings.TrimSuffix(task.Name, filepath.Ext(task.Name))
	name := base + hlsFileExtension(pl)
	final := uniqueDownloadPath(task.Dir, name)
	a.updateTask(task, func() {
		task.Kind = "hls"
		task.Name = filepath.Base(final)
		task.Total = int64(len(pl.Segments))
		task.Done = 0
	})

	partsDir := filepath.Join(task.Dir, "."+filepath.Base(final)+".parts")
	if err := os.MkdirAll(partsDir, 0o755); err != nil {
		return err
	}
	if err := a.downloadHLSSegments(ctx, task, pl, partsDir); err != nil {
		return err
	}
	part := downloadFinalPath(task) + ".part"
	if err := mergeHLSParts(partsDir, part, pl, len(pl.Segments)); err != nil {
		return err
	}
	if err := os.Rename(part, downloadFinalPath(task)); err != nil {
		return err
	}
	_ = os.RemoveAll(partsDir)
	return nil
}

func hlsSegmentPath(partsDir string, index int) string {
	return filepath.Join(partsDir, fmt.Sprintf("seg-%06d", index))
}

func (a *app) downloadHLSSegments(ctx context.Context, task *downloadTask, pl hlsPlaylist, partsDir string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	done := 0
	for index := range pl.Segments {
		if info, err := os.Stat(hlsSegmentPath(partsDir, index)); err == nil && info.Size() > 0 {
			done++
		}
	}
	a.updateTask(task, func() {
		task.Done = int64(done)
		task.Speed = 0
		task.ETA = 0
	})
	totalSegments := len(pl.Segments)
	sessionStart := time.Now()
	sampleAt := sessionStart
	var sampleBytes, downloadedBytes int64
	sessionSegments := 0
	var speed int64
	var progressMu sync.Mutex
	recordSegment := func(size int64) {
		progressMu.Lock()
		defer progressMu.Unlock()
		now := time.Now()
		downloadedBytes += size
		sessionSegments++
		speed = smoothDownloadSpeed(speed, downloadedBytes-sampleBytes, now.Sub(sampleAt))
		sampleAt, sampleBytes = now, downloadedBytes
		done++
		var eta int64
		if remaining := totalSegments - done; remaining > 0 && sessionSegments > 0 {
			if elapsed := now.Sub(sessionStart).Seconds(); elapsed > 0 {
				perSegment := elapsed / float64(sessionSegments)
				eta = int64(perSegment * float64(remaining))
				if eta < 1 {
					eta = 1
				}
			}
		}
		doneNow := int64(done)
		a.updateTask(task, func() {
			task.Done = doneNow
			task.Speed = speed
			task.ETA = eta
		})
	}

	keys := &hlsKeyCache{keys: map[string][]byte{}}
	if pl.Init != nil {
		initPath := filepath.Join(partsDir, "init")
		if info, statErr := os.Stat(initPath); statErr != nil || info.Size() == 0 {
			data, fetchErr := a.fetchHLSSegment(ctx, *pl.Init, 0, keys)
			if fetchErr != nil {
				return fetchErr
			}
			if writeErr := os.WriteFile(initPath+".tmp", data, 0o644); writeErr != nil {
				return writeErr
			}
			if renameErr := os.Rename(initPath+".tmp", initPath); renameErr != nil {
				return renameErr
			}
		}
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				path := hlsSegmentPath(partsDir, index)
				if info, err := os.Stat(path); err == nil && info.Size() > 0 {
					continue
				}
				data, err := a.fetchHLSSegment(ctx, pl.Segments[index], index, keys)
				if err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					return
				}
				if err := os.WriteFile(path+".tmp", data, 0o644); err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					return
				}
				if err := os.Rename(path+".tmp", path); err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					return
				}
				recordSegment(int64(len(data)))
			}
		}()
	}
	for index := range pl.Segments {
		select {
		case jobs <- index:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

type hlsKeyCache struct {
	mu   sync.Mutex
	keys map[string][]byte
}

func (c *hlsKeyCache) get(ctx context.Context, uri string) ([]byte, error) {
	if uri == "" {
		return nil, errors.New("HLS 分片声明了加密但没有密钥地址")
	}
	c.mu.Lock()
	if key, ok := c.keys[uri]; ok {
		c.mu.Unlock()
		return key, nil
	}
	c.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, err
	}
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("读取解密密钥失败：HTTP %d", resp.StatusCode)
	}
	key, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return nil, err
	}
	if len(key) != 16 {
		return nil, errors.New("HLS 解密密钥长度不是 16 字节")
	}
	c.mu.Lock()
	c.keys[uri] = key
	c.mu.Unlock()
	return key, nil
}

func (a *app) fetchHLSSegment(ctx context.Context, segment hlsSegment, index int, keys *hlsKeyCache) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, segment.URL, nil)
	if err != nil {
		return nil, err
	}
	if segment.Length > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", segment.Offset, segment.Offset+segment.Length-1))
	}
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("下载分片失败：HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if segment.Key == nil || !strings.EqualFold(segment.Key.Method, "AES-128") {
		return data, nil
	}
	key, err := keys.get(ctx, segment.Key.URI)
	if err != nil {
		return nil, err
	}
	return decryptHLSSegment(key, segment.Key.IV, index, data)
}

// decryptHLSSegment decrypts one AES-128-CBC segment. Without an explicit IV the
// media sequence number is the IV, as the HLS spec says; this playlist starts
// at sequence 0, so the segment index stands in for it.
func decryptHLSSegment(key, iv []byte, index int, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(iv) != aes.BlockSize {
		iv = make([]byte, aes.BlockSize)
		value := uint64(index)
		for i := aes.BlockSize - 1; i >= 0 && value > 0; i-- {
			iv[i] = byte(value)
			value >>= 8
		}
	}
	if len(data)%aes.BlockSize != 0 || len(data) == 0 {
		return nil, errors.New("HLS 分片长度不是 AES 块大小的整数倍")
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	if padded := int(out[len(out)-1]); padded > 0 && padded <= aes.BlockSize && padded <= len(out) {
		out = out[:len(out)-padded]
	}
	return out, nil
}

// mergeHLSParts concatenates the init section and the segments in order.
func mergeHLSParts(partsDir, out string, pl hlsPlaylist, count int) error {
	file, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	copyPart := func(path string) error {
		source, err := os.Open(path)
		if err != nil {
			return err
		}
		defer source.Close()
		_, err = io.Copy(file, source)
		return err
	}
	if pl.Init != nil {
		// The init section is fetched as segment -1 by the caller's cache.
		if err := copyPart(filepath.Join(partsDir, "init")); err != nil {
			return err
		}
	}
	for index := 0; index < count; index++ {
		if err := copyPart(hlsSegmentPath(partsDir, index)); err != nil {
			return err
		}
	}
	return file.Close()
}

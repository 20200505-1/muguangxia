package pan

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// DownloadSpec is the original-file download location for one cloud-drive file,
// including any temporary authorization headers required by the CDN.
type DownloadSpec struct {
	URL      string
	Filename string
	Size     int64
	Headers  map[string]string
	// Cleanup, when non-nil, removes the task's temporary cloud-drive transfer
	// folder after the download finishes, fails, or is canceled.
	Cleanup func(context.Context) error
}

// ResolveDownload resolves the original-file download address for a shared file.
// It is used by 幕光匣's own download manager; no external download tool is needed.
func ResolveDownload(ctx context.Context, item FileItem) (DownloadSpec, error) {
	if item.FileID == "" || item.ShareID == "" {
		return DownloadSpec{}, fmt.Errorf("网盘文件信息不完整，请重新解析分享链接")
	}
	switch item.Provider {
	case ProviderQuark, ProviderUC:
		return sharedQuarkClient(item.Provider).ResolveDownload(ctx, item)
	case ProviderAli:
		return sharedAliClient().ResolveDownload(ctx, item)
	case ProviderBaidu:
		return sharedBaiduClient().ResolveDownload(ctx, item)
	case Provider115:
		return sharedP115Client().ResolveDownload(ctx, item)
	case ProviderPikPak:
		return resolvePikPakDownload(ctx, item)
	default:
		return DownloadSpec{}, fmt.Errorf("暂不支持下载%s文件", item.Provider.Label())
	}
}

// quarkOriginalDownload fetches the original (untranscoded) download URL for a
// saved Quark/UC file. Keeping it separate from ResolveSavedFile guarantees a
// download task never silently receives an HLS transcode URL.
func (c *quarkClient) originalDownload(ctx context.Context, savedFid, filename string, size int64) (DownloadSpec, error) {
	baseCookie, err := c.cookie()
	if err != nil {
		return DownloadSpec{}, err
	}
	var dlResp []struct {
		DownloadURL string `json:"download_url"`
		FileName    string `json:"file_name"`
		Size        int64  `json:"size"`
	}
	endpoint := "/file/download"
	if c.provider == ProviderUC {
		endpoint += "?sys=win32&ve=1.6.1"
	} else {
		endpoint += "?sys=win32&ve=3.23.2"
	}
	cookies, err := c.doJSON(ctx, http.MethodPost, endpoint, map[string]any{"fids": []string{savedFid}}, true, &dlResp)
	if err != nil {
		return DownloadSpec{}, err
	}
	if len(dlResp) == 0 || strings.TrimSpace(dlResp[0].DownloadURL) == "" {
		return DownloadSpec{}, fmt.Errorf("%s未返回原文件下载地址，请检查账号登录状态或稍后重试", c.provider.Label())
	}
	dl := dlResp[0]
	hdr := map[string]string{
		"User-Agent": c.ua,
		"Referer":    c.referer,
		"Cookie":     mergeCookies(baseCookie, cookies),
	}
	if name := firstNonEmpty(dl.FileName, filename); name != "" {
		filename = name
	}
	if dl.Size > 0 {
		size = dl.Size
	}
	return DownloadSpec{URL: strings.TrimSpace(dl.DownloadURL), Filename: filename, Size: size, Headers: hdr}, nil
}

// ResolveDownload creates a task-isolated temporary folder, transfers the
// shared file into it and resolves its original download URL. Cleanup removes
// only that task folder when the download ends.
func (c *quarkClient) ResolveDownload(ctx context.Context, item FileItem) (DownloadSpec, error) {
	taskDirFid, err := c.createTaskTempDir(ctx)
	if err != nil {
		return DownloadSpec{}, err
	}
	cleanup := func(cleanupCtx context.Context) error {
		return c.deleteAndPurge(cleanupCtx, []string{taskDirFid})
	}
	savedFid, err := c.saveShareFileToDir(ctx, item, taskDirFid)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = cleanup(cleanupCtx)
		cancel()
		if isCapacityLimitErr(err) {
			return DownloadSpec{}, formatCapacityLimitErr(c.provider, item.Size)
		}
		return DownloadSpec{}, fmt.Errorf("转存%s文件失败：%w", c.provider.Label(), err)
	}
	spec, err := c.originalDownload(ctx, savedFid, item.Name, item.Size)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = cleanup(cleanupCtx)
		cancel()
		return DownloadSpec{}, err
	}
	spec.Cleanup = cleanup
	return spec, nil
}

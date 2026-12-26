package pan

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	aliDownloadCanary  = "client=Android,app=adrive,version=v4.1.0"
	aliWebCanary       = "client=web,app=adrive,version=v6.8.12"
	aliDownloadReferer = "https://www.aliyundrive.com/"
)

type aliDownloadResponse struct {
	URL         string `json:"url"`
	DownloadURL string `json:"download_url"`
	CDNURL      string `json:"cdn_url"`
	Size        int64  `json:"size"`
	FileID      string `json:"file_id"`
	Type        string `json:"type"`
}

func pickAliDownloadURL(r aliDownloadResponse, allowGenericURL bool) string {
	candidates := []string{r.DownloadURL, r.CDNURL}
	if allowGenericURL {
		candidates = append(candidates, r.URL)
	}
	for _, raw := range candidates {
		s := strings.TrimSpace(raw)
		if strings.HasPrefix(strings.ToLower(s), "https://") || strings.HasPrefix(strings.ToLower(s), "http://") {
			return s
		}
	}
	return ""
}

// waitAliTask polls an asynchronous Alipan copy task with signed device headers.
func (c *aliClient) waitAliTask(ctx context.Context, taskID string) error {
	if strings.TrimSpace(taskID) == "" {
		return nil
	}
	for attempt := 0; attempt < 80; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var resp struct {
			State   string `json:"state"`
			Message string `json:"message"`
		}
		if err := c.postSignedJSON(ctx, "/v2/async_task/get", map[string]any{"async_task_id": taskID}, nil, "", &resp); err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(resp.State)) {
		case "succeed", "success":
			return nil
		case "failed", "fail", "cancelled":
			msg := strings.TrimSpace(resp.Message)
			if msg == "" {
				msg = "阿里云盘转存失败"
			}
			return fmt.Errorf("%s", msg)
		}
		select {
		case <-time.After(700 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("阿里云盘转存仍在处理中，请稍后重试")
}

func (c *aliClient) trashAliFolder(ctx context.Context, driveID, folderID string) error {
	if strings.TrimSpace(driveID) == "" || strings.TrimSpace(folderID) == "" {
		return nil
	}
	err := c.postSignedJSON(ctx, "/v2/recyclebin/trash", map[string]any{
		"drive_id": driveID,
		"file_id":  folderID,
	}, nil, "", nil)
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "notfound") || strings.Contains(msg, "不存在") || strings.Contains(msg, "回收站") {
		return nil
	}
	return err
}

func (c *aliClient) bestEffortTrashAliFolder(driveID, folderID string) {
	if strings.TrimSpace(folderID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = c.trashAliFolder(ctx, driveID, folderID)
}

// ResolveDownload copies the shared file into a temporary folder in the user's
// drive and resolves its original download URL. This matches the same share
// transfer path used by 阿里云盘 clients for files that cannot be downloaded
// directly from the share endpoint.
func (c *aliClient) ResolveDownload(ctx context.Context, item FileItem) (DownloadSpec, error) {
	accessToken, driveID, err := c.ensureAccessToken(ctx)
	if err != nil {
		return DownloadSpec{}, err
	}
	if _, driveID, err = c.accountInfo(ctx, accessToken, driveID); err != nil {
		return DownloadSpec{}, err
	}
	if driveID == "" {
		return DownloadSpec{}, fmt.Errorf("阿里云盘未返回可用存储空间，请重新登录")
	}
	stoken, err := c.shareToken(ctx, item.ShareID, item.Passcode)
	if err != nil {
		return DownloadSpec{}, err
	}

	// Create an isolated temporary folder for this transfer. It is deleted by
	// DownloadSpec.Cleanup after the task succeeds, fails, or is canceled.
	folderName := fmt.Sprintf("幕光匣临时下载_%d", time.Now().UnixNano())
	var folderResp struct {
		FileID  string `json:"file_id"`
		DriveID string `json:"drive_id"`
	}
	err = c.postSignedJSON(ctx, "/adrive/v2/file/createWithFolders", map[string]any{
		"drive_id":        driveID,
		"parent_file_id":  "root",
		"name":            folderName,
		"type":            "folder",
		"check_name_mode": "ignore",
	}, nil, "", &folderResp)
	if err != nil {
		return DownloadSpec{}, err
	}
	folderID := strings.TrimSpace(folderResp.FileID)
	if folderID == "" {
		return DownloadSpec{}, fmt.Errorf("阿里云盘未返回临时目录标识，请稍后重试")
	}
	cleanup := func(cleanupCtx context.Context) error {
		return c.trashAliFolder(cleanupCtx, driveID, folderID)
	}

	// Copy the shared file into that folder.
	var copyResp struct {
		FileID      string `json:"file_id"`
		DriveID     string `json:"drive_id"`
		Name        string `json:"name"`
		AsyncTaskID string `json:"async_task_id"`
	}
	err = c.postSignedJSON(ctx, "/adrive/v2/file/copy", map[string]any{
		"share_id":          item.ShareID,
		"file_id":           item.FileID,
		"auto_rename":       true,
		"to_parent_file_id": folderID,
		"to_drive_id":       driveID,
	}, map[string]string{"x-share-token": stoken}, "", &copyResp)
	if err != nil {
		c.bestEffortTrashAliFolder(driveID, folderID)
		return DownloadSpec{}, err
	}
	if err := c.waitAliTask(ctx, copyResp.AsyncTaskID); err != nil {
		c.bestEffortTrashAliFolder(driveID, folderID)
		return DownloadSpec{}, err
	}
	copiedID := strings.TrimSpace(copyResp.FileID)
	if copiedID == "" {
		var listResp struct {
			Items []struct {
				FileID string `json:"file_id"`
				Name   string `json:"name"`
				Type   string `json:"type"`
				Size   int64  `json:"size"`
			} `json:"items"`
		}
		err := c.postSignedJSON(ctx, "/adrive/v3/file/list", map[string]any{
			"drive_id":        driveID,
			"parent_file_id":  folderID,
			"limit":           100,
			"order_by":        "name",
			"order_direction": "ASC",
		}, nil, "", &listResp)
		if err != nil {
			c.bestEffortTrashAliFolder(driveID, folderID)
			return DownloadSpec{}, err
		}
		for _, f := range listResp.Items {
			if f.Type == "folder" {
				continue
			}
			if f.Name == item.Name || copiedID == "" {
				copiedID = f.FileID
				if f.Size > 0 && item.Size == 0 {
					item.Size = f.Size
				}
				if f.Name == item.Name {
					break
				}
			}
		}
	}
	if copiedID == "" {
		c.bestEffortTrashAliFolder(driveID, folderID)
		return DownloadSpec{}, fmt.Errorf("阿里云盘转存完成但未找到文件，请稍后重试")
	}

	// Resolve the dedicated original-file download endpoint first.
	var dlResp aliDownloadResponse
	err = c.postSignedJSON(ctx, "/v2/file/get_download_url", map[string]any{
		"drive_id":   driveID,
		"file_id":    copiedID,
		"expire_sec": 14400,
	}, nil, aliDownloadCanary, &dlResp)
	if err != nil {
		c.bestEffortTrashAliFolder(driveID, folderID)
		return DownloadSpec{}, err
	}
	if dlResp.Type == "folder" {
		c.bestEffortTrashAliFolder(driveID, folderID)
		return DownloadSpec{}, fmt.Errorf("阿里云盘返回的是文件夹，无法直接下载")
	}
	url := pickAliDownloadURL(dlResp, true)
	size := item.Size
	if size <= 0 {
		size = dlResp.Size
	}
	if url == "" {
		// Older API deployments omit download_url from get_download_url; the
		// file detail endpoint still provides a signed download URL.
		var detail aliDownloadResponse
		err = c.postSignedJSON(ctx, "/v2/file/get", map[string]any{
			"drive_id":       driveID,
			"file_id":        copiedID,
			"fields":         "*",
			"url_expire_sec": 14400,
		}, nil, aliDownloadCanary, &detail)
		if err != nil {
			c.bestEffortTrashAliFolder(driveID, folderID)
			return DownloadSpec{}, err
		}
		url = pickAliDownloadURL(detail, false)
		if size <= 0 {
			size = detail.Size
		}
	}
	if url == "" {
		c.bestEffortTrashAliFolder(driveID, folderID)
		return DownloadSpec{}, fmt.Errorf("阿里云盘未返回原文件下载地址，请确认文件权限或稍后重试")
	}
	name := firstNonEmpty(copyResp.Name, item.Name)
	return DownloadSpec{
		URL:      url,
		Filename: name,
		Size:     size,
		Headers: map[string]string{
			"User-Agent": aliUA,
			"Referer":    aliDownloadReferer,
		},
		Cleanup: cleanup,
	}, nil
}

// CleanupAliTemp removes stale temporary download folders created by
// ResolveDownload. It is best-effort and returns the number removed.
func CleanupAliTemp(ctx context.Context) (int, error) {
	c := sharedAliClient()
	accessToken, driveID, err := c.ensureAccessToken(ctx)
	if err != nil {
		return 0, err
	}
	userID, driveID, err := c.accountInfo(ctx, accessToken, driveID)
	if err != nil {
		return 0, err
	}
	if driveID != "" {
		removed := 0
		marker := ""
		for page := 1; page <= 50; page++ {
			var resp struct {
				Items []struct {
					FileID string `json:"file_id"`
					Name   string `json:"name"`
					Type   string `json:"type"`
				} `json:"items"`
				NextMarker string `json:"next_marker"`
			}
			body := map[string]any{
				"drive_id":       driveID,
				"parent_file_id": "root",
				"limit":          100,
				"order_by":       "name",
			}
			if marker != "" {
				body["marker"] = marker
			}
			err := c.postSignedJSON(ctx, "/adrive/v3/file/list", body, nil, "", &resp)
			if err != nil {
				return removed, err
			}
			for _, f := range resp.Items {
				if f.Type != "folder" || !strings.HasPrefix(f.Name, "幕光匣临时下载_") {
					continue
				}
				if err := c.postSignedJSON(ctx, "/v2/recyclebin/trash", map[string]any{
					"drive_id": driveID,
					"file_id":  f.FileID,
				}, nil, "", nil); err == nil {
					removed++
				}
			}
			if resp.NextMarker == "" || resp.NextMarker == marker || len(resp.Items) < 100 {
				break
			}
			marker = resp.NextMarker
		}
		removed += c.cleanupAliOpenPlaybackTemps(ctx, accessToken, userID)
		return removed, nil
	}
	return c.cleanupAliOpenPlaybackTemps(ctx, accessToken, userID), nil
}

package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	netSpeedHistoryKeyName      = "netspeed-history.key"
	netSpeedHistoryEnvelopeVer  = 2
	netSpeedHistoryEnvelopeAlg  = "AES-256-GCM"
	netSpeedHistoryEnvelopeAAD  = "muguangxia-netspeed-history-v2"
	netSpeedHistoryKeySizeBytes = 32
)

// netSpeedHistoryEnvelope 是测速历史落盘时的加密信封。
// 记录内容用 AES-256-GCM 加密后再写入，文件里只保留算法、随机 nonce 和密文，
// 不包含节点名称、出口归属地或测速数值明文。主密钥放在同目录单独的 key 文件里。
type netSpeedHistoryEnvelope struct {
	Version    int    `json:"version"`
	Algorithm  string `json:"algorithm"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

func netSpeedHistoryKeyPath(historyPath string) string {
	return filepath.Join(filepath.Dir(historyPath), netSpeedHistoryKeyName)
}

func readNetSpeedHistoryKey(keyPath string) ([]byte, error) {
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	if len(key) != netSpeedHistoryKeySizeBytes {
		return nil, fmt.Errorf("测速记录密钥长度异常（%d 字节）", len(key))
	}
	return key, nil
}

func loadOrCreateNetSpeedHistoryKey(keyPath string) ([]byte, error) {
	if key, err := readNetSpeedHistoryKey(keyPath); err == nil {
		return key, nil
	}
	key := make([]byte, netSpeedHistoryKeySizeBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成测速记录密钥失败：%w", err)
	}
	if err := writeNetSpeedFileAtomic(keyPath, key); err != nil {
		return nil, fmt.Errorf("保存测速记录密钥失败：%w", err)
	}
	return key, nil
}

func writeNetSpeedFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".netspeed-*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpName)
	}
	if err := f.Chmod(0o600); err != nil {
		// Windows 上 Chmod 语义有限，失败不阻断保存。
		_ = err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func saveNetSpeedHistoryEncrypted(path string, records []netSpeedResult) error {
	if records == nil {
		records = []netSpeedResult{}
	}
	key, err := loadOrCreateNetSpeedHistoryKey(netSpeedHistoryKeyPath(path))
	if err != nil {
		return err
	}
	plain, err := json.Marshal(records)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte(netSpeedHistoryEnvelopeAAD))
	envelope := netSpeedHistoryEnvelope{
		Version:    netSpeedHistoryEnvelopeVer,
		Algorithm:  netSpeedHistoryEnvelopeAlg,
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(sealed),
	}
	out, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return err
	}
	return writeNetSpeedFileAtomic(path, out)
}

func loadNetSpeedHistoryEncrypted(path string) (records []netSpeedResult, legacy bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, nil
	}
	if trimmed[0] == '[' {
		// 兼容 v0.1.9 及之前直接写 JSON 数组的明文历史，读取后在保存时迁移为加密格式。
		if err := json.Unmarshal(trimmed, &records); err != nil {
			return nil, false, err
		}
		return records, true, nil
	}
	var envelope netSpeedHistoryEnvelope
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil, false, fmt.Errorf("测速记录格式无法识别：%w", err)
	}
	if envelope.Version != netSpeedHistoryEnvelopeVer || envelope.Algorithm != netSpeedHistoryEnvelopeAlg {
		return nil, false, errors.New("测速记录加密版本不受支持")
	}
	nonce, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil {
		return nil, false, fmt.Errorf("测速记录 nonce 无效：%w", err)
	}
	sealed, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil {
		return nil, false, fmt.Errorf("测速记录密文无效：%w", err)
	}
	key, err := readNetSpeedHistoryKey(netSpeedHistoryKeyPath(path))
	if err != nil {
		return nil, false, fmt.Errorf("读取测速记录密钥失败：%w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, false, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, false, errors.New("测速记录 nonce 长度无效")
	}
	plain, err := gcm.Open(nil, nonce, sealed, []byte(netSpeedHistoryEnvelopeAAD))
	if err != nil {
		return nil, false, errors.New("测速记录校验失败，文件可能已损坏或被修改")
	}
	if err := json.Unmarshal(plain, &records); err != nil {
		return nil, false, fmt.Errorf("测速记录内容无效：%w", err)
	}
	return records, false, nil
}

package pan

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// aliDeviceIdentity is the persistent per-account web-device identity used for
// Aliyun's recoverable secp256k1 device-session signature. It is kept separate
// from account credentials so rotating tokens never changes the device identity.
type aliDeviceIdentity struct {
	DeviceID      string `json:"device_id,omitempty"`
	PrivateKey    string `json:"private_key,omitempty"`
	SessionID     string `json:"device_session_id,omitempty"`
	Signature     string `json:"signature,omitempty"`
	ExpiresAtUnix int64  `json:"session_expires_at,omitempty"`
}

type aliOpenIdentity struct {
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"` // Unix milliseconds
	UserID       string `json:"user_id,omitempty"`
}

type clientIdentityData struct {
	BaiduDeviceID  string                       `json:"baidu_device_id,omitempty"`
	PikPakDeviceID string                       `json:"pikpak_device_id,omitempty"`
	PikPakProfile  string                       `json:"pikpak_profile,omitempty"`
	AliDevices     map[string]aliDeviceIdentity `json:"ali_devices,omitempty"`
	AliOpen        map[string]aliOpenIdentity   `json:"ali_open,omitempty"`
}

type clientIdentityStore struct {
	mu     sync.Mutex
	path   string
	loaded bool
	data   clientIdentityData
}

var clientIdentities clientIdentityStore

var baiduDeviceIDPattern = regexp.MustCompile(`^[A-Fa-f0-9]{32}\|0$`)
var pikpakDeviceIDPattern = regexp.MustCompile(`^[A-Fa-f0-9]{32}$`)

// SetClientIdentityPath sets the JSON file used for persistent client device
// identities. Passing an empty path resets to memory-only state (used by tests).
func SetClientIdentityPath(path string) {
	clientIdentities.mu.Lock()
	defer clientIdentities.mu.Unlock()
	clientIdentities.path = strings.TrimSpace(path)
	clientIdentities.loaded = false
	clientIdentities.data = clientIdentityData{}
}

func (s *clientIdentityStore) loadLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var data clientIdentityData
	if json.Unmarshal(raw, &data) == nil {
		s.data = data
	}
	if s.data.AliDevices == nil {
		s.data.AliDevices = map[string]aliDeviceIdentity{}
	}
	if s.data.AliOpen == nil {
		s.data.AliOpen = map[string]aliOpenIdentity{}
	}
}

func (s *clientIdentityStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".client-identity-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *clientIdentityStore) baiduDeviceID() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if baiduDeviceIDPattern.MatchString(s.data.BaiduDeviceID) {
		return strings.ToUpper(s.data.BaiduDeviceID), nil
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("生成百度设备标识失败：%w", err)
	}
	id := strings.ToUpper(hex.EncodeToString(raw)) + "|0"
	s.data.BaiduDeviceID = id
	_ = s.saveLocked()
	return id, nil
}

func (s *clientIdentityStore) pikpakDeviceID() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if pikpakDeviceIDPattern.MatchString(s.data.PikPakDeviceID) {
		return s.data.PikPakDeviceID, nil
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("生成 PikPak 设备标识失败：%w", err)
	}
	id := strings.ToLower(hex.EncodeToString(raw))
	s.data.PikPakDeviceID = id
	_ = s.saveLocked()
	return id, nil
}

func (s *clientIdentityStore) pikpakSavedProfile() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	return strings.TrimSpace(s.data.PikPakProfile)
}

func (s *clientIdentityStore) setPikPakProfile(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	name = strings.TrimSpace(name)
	if name == "" || s.data.PikPakProfile == name {
		return
	}
	s.data.PikPakProfile = name
	if s.path != "" {
		_ = s.saveLocked()
	}
}

func (s *clientIdentityStore) aliDevice(userID string) (aliDeviceIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if s.data.AliDevices == nil {
		s.data.AliDevices = map[string]aliDeviceIdentity{}
	}
	id := s.data.AliDevices[userID]
	changed := false
	if strings.TrimSpace(id.DeviceID) == "" {
		id.DeviceID = newUUIDv4()
		changed = true
	}
	if strings.TrimSpace(id.PrivateKey) == "" {
		key, err := aliGeneratePrivateKey()
		if err != nil {
			return aliDeviceIdentity{}, err
		}
		id.PrivateKey = key
		changed = true
	}
	if changed {
		s.data.AliDevices[userID] = id
		_ = s.saveLocked()
	}
	return id, nil
}

func (s *clientIdentityStore) updateAliDevice(userID string, update func(*aliDeviceIdentity)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if s.data.AliDevices == nil {
		s.data.AliDevices = map[string]aliDeviceIdentity{}
	}
	id := s.data.AliDevices[userID]
	update(&id)
	s.data.AliDevices[userID] = id
	if s.path == "" {
		return nil
	}
	return s.saveLocked()
}

func (s *clientIdentityStore) aliOpenToken(userID string) aliOpenIdentity {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if s.data.AliOpen == nil {
		return aliOpenIdentity{}
	}
	return s.data.AliOpen[userID]
}

func (s *clientIdentityStore) setAliOpenToken(userID string, token aliOpenIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if s.data.AliOpen == nil {
		s.data.AliOpen = map[string]aliOpenIdentity{}
	}
	s.data.AliOpen[userID] = token
	if s.path == "" {
		return nil
	}
	return s.saveLocked()
}

func (s *clientIdentityStore) clearAliOpenToken(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if s.data.AliOpen == nil {
		return
	}
	if _, ok := s.data.AliOpen[userID]; !ok {
		return
	}
	delete(s.data.AliOpen, userID)
	if s.path != "" {
		_ = s.saveLocked()
	}
}

// ClearAliOpenIdentity drops all locally cached Alipan open-platform tokens
// (called when the user signs out of Alipan).
func ClearAliOpenIdentity() {
	clientIdentities.mu.Lock()
	defer clientIdentities.mu.Unlock()
	clientIdentities.loadLocked()
	if len(clientIdentities.data.AliOpen) == 0 {
		return
	}
	clientIdentities.data.AliOpen = map[string]aliOpenIdentity{}
	if clientIdentities.path != "" {
		_ = clientIdentities.saveLocked()
	}
}

func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is practically unrecoverable; fall back to a
		// timestamp-based identifier so the caller still gets a valid shape.
		now := fmt.Sprintf("%032x", os.Getpid())
		copy(b[:], []byte(now)[:16])
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

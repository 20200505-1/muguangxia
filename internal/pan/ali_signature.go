package pan

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

const aliAppID = "5dde4e1bdf9e4966b387ba58f4b3fdc3"

func aliGeneratePrivateKey() (string, error) {
	order := secp256k1.S256().N
	for {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", fmt.Errorf("生成阿里设备密钥失败：%w", err)
		}
		k := new(big.Int).SetBytes(raw[:])
		if k.Sign() > 0 && k.Cmp(order) < 0 {
			return hex.EncodeToString(raw[:]), nil
		}
	}
}

// aliSignDevice produces the compact recoverable secp256k1 signature and
// uncompressed public key expected by Alipan's web device session protocol.
// Message format: appId:deviceId:userId:nonce.
func aliSignDevice(privateKeyHex, deviceID, userID string, nonce int) (signature, publicKey string, err error) {
	rawKey, err := hex.DecodeString(strings.TrimSpace(privateKeyHex))
	if err != nil || len(rawKey) != 32 {
		return "", "", fmt.Errorf("阿里设备密钥格式无效，请重新登录")
	}
	order := secp256k1.S256().N
	k := new(big.Int).SetBytes(rawKey)
	if k.Sign() <= 0 || k.Cmp(order) >= 0 {
		return "", "", fmt.Errorf("阿里设备密钥无效，请重新登录")
	}
	key := secp256k1.PrivKeyFromBytes(rawKey)
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%s:%d", aliAppID, deviceID, userID, nonce)))
	compact := ecdsa.SignCompact(key, digest[:], false)
	if len(compact) != 65 {
		return "", "", fmt.Errorf("阿里设备签名失败")
	}
	recid := int(compact[0]) - 27
	if recid < 0 || recid > 3 {
		return "", "", fmt.Errorf("阿里设备签名格式无效")
	}
	signature = hex.EncodeToString(compact[1:65]) + fmt.Sprintf("%02x", recid)
	publicKey = hex.EncodeToString(key.PubKey().SerializeUncompressed())
	return signature, publicKey, nil
}

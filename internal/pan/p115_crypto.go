package pan

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// 115 网盘的 m115 传输加密协议（编码参数为 115 客户端公开的 RSA 混淆协议，
// 算法思路参考 MIT 许可的 SheltonZhu/115driver，Go 实现为独立编写）。

var p115Modulus, _ = new(big.Int).SetString(strings.Join([]string{
	"8686980c0f5a24c4b9d43020cd2c22703ff3f450756529058b1cf88f09b86021",
	"36477198a6e2683149659bd122c33592fdb5ad47944ad1ea4d36c6b172aad633",
	"8c3bb6ac6227502d010993ac967d1aef00f0c8e038de2e4d3bc2ec368af2e9f1",
	"0a6f1eda4f7262f136420c07c331b871bf139f74f3010e3c4fe57df3afb71683",
}, ""), 16)

var p115RSAExp = big.NewInt(65537)

var p115Seed = []byte{
	0xf0, 0xe5, 0x69, 0xae, 0xbf, 0xdc, 0xbf, 0x8a, 0x1a, 0x45, 0xe8, 0xbe,
	0x7d, 0xa6, 0x73, 0xb8, 0xde, 0x8f, 0xe7, 0xc4, 0x45, 0xda, 0x86, 0xc4,
	0x9b, 0x64, 0x8b, 0x14, 0x6a, 0xb4, 0xf1, 0xaa, 0x38, 0x01, 0x35, 0x9e,
	0x26, 0x69, 0x2c, 0x86, 0x00, 0x6b, 0x4f, 0xa5, 0x36, 0x34, 0x62, 0xa6,
	0x2a, 0x96, 0x68, 0x18, 0xf2, 0x4a, 0xfd, 0xbd, 0x6b, 0x97, 0x8f, 0x4d,
	0x8f, 0x89, 0x13, 0xb7, 0x6c, 0x8e, 0x93, 0xed, 0x0e, 0x0d, 0x48, 0x3e,
	0xd7, 0x2f, 0x88, 0xd8, 0xfe, 0xfe, 0x7e, 0x86, 0x50, 0x95, 0x4f, 0xd1,
	0xeb, 0x83, 0x26, 0x34, 0xdb, 0x66, 0x7b, 0x9c, 0x7e, 0x9d, 0x7a, 0x81,
	0x32, 0xea, 0xb6, 0x33, 0xde, 0x3a, 0xa9, 0x59, 0x34, 0x66, 0x3b, 0xaa,
	0xba, 0x81, 0x60, 0x48, 0xb9, 0xd5, 0x81, 0x9c, 0xf8, 0x6c, 0x84, 0x77,
	0xff, 0x54, 0x78, 0x26, 0x5f, 0xbe, 0xe8, 0x1e, 0x36, 0x9f, 0x34, 0x80,
	0x5c, 0x45, 0x2c, 0x9b, 0x76, 0xd5, 0x1b, 0x8f, 0xcc, 0xc3, 0xb8, 0xf5,
}

var p115ClientKey = []byte{0x78, 0x06, 0xad, 0x4c, 0x33, 0x86, 0x5d, 0x18, 0x4c, 0x01, 0x3f, 0x46}

type p115Cipher struct {
	key []byte
}

func newP115Cipher() (*p115Cipher, error) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成 115 加密参数失败：%w", err)
	}
	return &p115Cipher{key: key}, nil
}

func newP115CipherWithKey(key []byte) *p115Cipher {
	return &p115Cipher{key: append([]byte(nil), key...)}
}

func p115Derive(seed []byte, size int) []byte {
	out := make([]byte, size)
	for i := 0; i < size; i++ {
		out[i] = byte((int(seed[i])+int(p115Seed[size*i]))&0xff) ^ p115Seed[size*(size-i-1)]
	}
	return out
}

func p115XOR(data, key []byte) []byte {
	out := make([]byte, len(data))
	mod := len(data) % 4
	for i := range data {
		idx := i
		if i >= mod {
			idx = i - mod
		}
		out[i] = data[i] ^ key[idx%len(key)]
	}
	return out
}

func p115Reverse(data []byte) []byte {
	out := make([]byte, len(data))
	for i := range data {
		out[len(data)-1-i] = data[i]
	}
	return out
}

func p115RSA(in []byte) ([]byte, error) {
	value := new(big.Int).SetBytes(in)
	if value.Cmp(p115Modulus) >= 0 {
		return nil, errors.New("115 加密数据超出范围")
	}
	value.Exp(value, p115RSAExp, p115Modulus)
	out := value.FillBytes(make([]byte, 128))
	return out, nil
}

func (c *p115Cipher) encode(payload any) (string, error) {
	plain, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if len(c.key) != 16 {
		return "", errors.New("115 加密密钥长度无效")
	}
	inner := p115XOR(plain, p115Derive(c.key, 4))
	outer := p115XOR(p115Reverse(inner), p115ClientKey)
	raw := append(append([]byte(nil), c.key...), outer...)

	var out bytes.Buffer
	for offset := 0; offset < len(raw); offset += 117 {
		end := offset + 117
		if end > len(raw) {
			end = len(raw)
		}
		part := raw[offset:end]
		block := make([]byte, 0, 128)
		block = append(block, 0, 2)
		// 125-len(part) 个 1..255 的随机非零填充字节。
		randomLen := 125 - len(part)
		fill := make([]byte, randomLen)
		if _, err := rand.Read(fill); err != nil {
			return "", err
		}
		for i := range fill {
			if fill[i] == 0 {
				fill[i] = 1
			}
		}
		block = append(block, fill...)
		block = append(block, 0)
		block = append(block, part...)
		enc, err := p115RSA(block)
		if err != nil {
			return "", err
		}
		out.Write(enc)
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

func (c *p115Cipher) decode(encoded string) (map[string]any, error) {
	if len(encoded) > 1024*1024 {
		return nil, errors.New("115 响应过大")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("115 响应不是有效的 Base64：%w", err)
	}
	if len(raw) == 0 || len(raw)%128 != 0 {
		return nil, errors.New("115 加密响应长度无效")
	}
	var decrypted []byte
	for offset := 0; offset < len(raw); offset += 128 {
		block, err := p115RSA(raw[offset : offset+128])
		if err != nil {
			return nil, err
		}
		sep := -1
		for i := 2; i < len(block); i++ {
			if block[i] == 0 {
				sep = i
				break
			}
		}
		if block[0] != 0 || (block[1] != 1 && block[1] != 2) || sep < 10 {
			return nil, errors.New("115 加密响应填充无效")
		}
		decrypted = append(decrypted, block[sep+1:]...)
	}
	if len(decrypted) <= 16 {
		return nil, errors.New("115 加密响应为空")
	}
	serverKey := decrypted[:16]
	inner := p115XOR(p115Reverse(p115XOR(decrypted[16:], p115Derive(serverKey, 12))), p115Derive(c.key, 4))
	var result map[string]any
	if err := json.Unmarshal(inner, &result); err != nil {
		return nil, fmt.Errorf("115 下载响应无法解密：%w", err)
	}
	return result, nil
}

// decodeInto decrypts a response and fills out with its JSON document.
func (c *p115Cipher) decodeInto(encoded string, out any) error {
	doc, err := c.decode(encoded)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

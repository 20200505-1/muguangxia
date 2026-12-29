package pan

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// CheckCredentials validates a candidate credential set against the cloud
// drive API without changing the process-wide saved credentials. It is used by
// the manual login dialog to verify text the user pasted before saving it
// locally. PikPak may rotate its access token; the returned credentials carry
// the refreshed values so the caller can persist them.
func CheckCredentials(ctx context.Context, provider Provider, creds Credentials) (AuthStatus, Credentials, error) {
	switch provider {
	case ProviderQuark, ProviderUC:
		status, err := NewQuarkClient(ClientOptions{Provider: provider, Credentials: &creds}).CheckAuth(ctx)
		return status, creds, err
	case ProviderAli:
		status, err := NewAliClient(AliClientOptions{Credentials: &creds}).CheckAuth(ctx)
		return status, creds, err
	case ProviderBaidu:
		status, err := NewBaiduClient(BaiduClientOptions{Credentials: &creds}).CheckAuth(ctx)
		return status, creds, err
	case Provider115:
		client := &p115Client{
			httpClient: &http.Client{Timeout: 30 * time.Second},
			credsFn:    func() Credentials { return creds },
		}
		status, err := client.CheckAuth(ctx)
		return status, creds, err
	case ProviderPikPak:
		return CheckPikPakCredentials(ctx, creds)
	default:
		return AuthStatus{Provider: provider}, creds, fmt.Errorf("暂不支持验证%s登录信息", provider.Label())
	}
}

package models

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	ErrExternalTokenRejected  = errors.New("外部身份令牌无效")
	ErrExternalProviderFailed = errors.New("外部身份服务暂不可用")
)

// UserCenterVerifier 用外部访问令牌向可信用户中心读取已验证的用户身份。
// 目标地址只来自部署配置，并关闭重定向，避免把 Bearer 令牌转发给其他地址。
type UserCenterVerifier struct {
	endpoint string
	client   *http.Client
}

func NewUserCenterVerifier(endpoint string) (*UserCenterVerifier, error) {
	target, err := url.Parse(endpoint)
	if err != nil || target.Host == "" || target.Scheme != "https" ||
		target.User != nil || target.Fragment != "" {
		return nil, fmt.Errorf("外部身份资料地址必须是有效的 HTTPS URL")
	}
	return &UserCenterVerifier{
		endpoint: target.String(),
		client: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (v *UserCenterVerifier) Verify(ctx context.Context, token string) (ExternalUserProfile, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 8192 {
		return ExternalUserProfile{}, ErrValidation
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, v.endpoint, nil)
	if err != nil {
		return ExternalUserProfile{}, ErrExternalProviderFailed
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	response, err := v.client.Do(request)
	if err != nil {
		return ExternalUserProfile{}, ErrExternalProviderFailed
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return ExternalUserProfile{}, ErrExternalTokenRejected
	}
	if response.StatusCode != http.StatusOK {
		return ExternalUserProfile{}, ErrExternalProviderFailed
	}

	// Only the provider-supplied stable subject identifies the account.
	var info struct {
		ID       string `json:"id"`
		Subject  string `json:"sub"`
		Nickname string `json:"nickname"`
		Name     string `json:"name"`
		Picture  string `json:"picture"`
		Avatar   string `json:"avatar_url"`
	}
	const maxProfileBytes = 32 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProfileBytes+1))
	if err != nil || len(body) > maxProfileBytes || json.Unmarshal(body, &info) != nil {
		return ExternalUserProfile{}, ErrExternalProviderFailed
	}
	subject := strings.TrimSpace(info.Subject)
	if subject == "" {
		subject = strings.TrimSpace(info.ID)
	}
	if subject == "" || len(subject) > 512 {
		return ExternalUserProfile{}, ErrExternalProviderFailed
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(subject)))
	displayName := strings.TrimSpace(info.Nickname)
	if displayName == "" {
		displayName = strings.TrimSpace(info.Name)
	}
	nameRunes := []rune(displayName)
	if len(nameRunes) > maxNicknameRunes {
		displayName = string(nameRunes[:maxNicknameRunes])
	}
	avatar := strings.TrimSpace(info.Picture)
	if avatar == "" {
		avatar = strings.TrimSpace(info.Avatar)
	}
	parsed, err := url.Parse(avatar)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || len(avatar) > 2048 {
		avatar = ""
	}
	return ExternalUserProfile{
		ExternalID: "user-center:" + digest,
		Username:   "uc_" + digest[:40],
		Nickname:   displayName,
		AvatarURL:  avatar,
	}, nil
}

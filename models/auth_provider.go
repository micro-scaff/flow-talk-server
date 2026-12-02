package models

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const maxDemoAccessTokenRunes = 96

var (
	// ErrUnsupportedAuthProvider 表示客户端传入的 provider 当前没有对应校验器。
	ErrUnsupportedAuthProvider = errors.New("不支持的外部身份提供方")
)

// ExternalUserProfile 是外部身份系统返回给 IM 服务的用户资料。
// IM 只信任 external_id 作为稳定映射键，昵称和头像可以随外部系统变化同步更新。
type ExternalUserProfile struct {
	ExternalID string
	Username   string
	Nickname   string
	AvatarURL  string
}

// TokenVerifier 抽象外部 access_token 校验。
// 当前实现只有 DemoTokenVerifier，后续接企业 SSO、OAuth 或网关时只需要新增 verifier。
type TokenVerifier interface {
	Verify(accessToken string) (ExternalUserProfile, error)
}

// AuthProvider 把 provider 名称和 verifier 绑定起来。
type AuthProvider struct {
	Name     string
	Verifier TokenVerifier
}

// DemoTokenVerifier 是本地开发用的外部身份模拟器。
// 规则：access_token 非空即可通过；使用测试令牌的摘要映射身份。
type DemoTokenVerifier struct{}

func (DemoTokenVerifier) Verify(accessToken string) (ExternalUserProfile, error) {
	// demo provider 只用于本地开发联调，不访问真实第三方系统。
	// 真实 provider 应在这里调用外部服务校验 access_token，并返回可信的 external_id。
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" || utf8.RuneCountInString(accessToken) > maxDemoAccessTokenRunes {
		return ExternalUserProfile{}, ErrValidation
	}

	// 使用摘要作为稳定的测试账号标识，避免把客户端输入放入公开账号名或昵称。
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(accessToken)))
	externalID := "demo-sha256:" + digest
	username := "demo_" + digest[:32]
	return ExternalUserProfile{
		ExternalID: externalID,
		Username:   username,
		Nickname:   username,
	}, nil
}

func verifierForProvider(provider string) (TokenVerifier, error) {
	// provider 路由集中放在这里。
	// 后续新增企业微信、OAuth、内部网关等 provider 时，只扩展这个 switch 或替换成注册表即可。
	// 不允许客户端直接指定任意回调地址或 verifier 名称，避免把登录校验变成开放代理。
	switch strings.TrimSpace(provider) {
	case "demo":
		return DemoTokenVerifier{}, nil
	default:
		return nil, ErrUnsupportedAuthProvider
	}
}

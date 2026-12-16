// 职责: 定义密码登录前调用的人机验证钩子类型及失败/不可用错误。
// 关联文件:
//   internal/server/api/auth.go
//   internal/commercial/captcha.go
//   internal/commercial/fx_module.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   实现由商业模块以 fx 命名值 signin_captcha 提供；未提供或值为 nil 时，登录与上游一致不校验验证码。

package biz

import (
	"context"
	"errors"
)

var (
	// ErrCaptchaFailed means the visitor's captcha token was missing, invalid or expired.
	ErrCaptchaFailed = errors.New("captcha verification failed")
	// ErrCaptchaUnavailable means the captcha provider could not be reached or rejected the server secret.
	ErrCaptchaUnavailable = errors.New("captcha verification service unavailable")
)

// SignInCaptcha checks the visitor's captcha token before the sign-in limiter consumes an attempt.
type SignInCaptcha func(ctx context.Context, clientIP, token string) error

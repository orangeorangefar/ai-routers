// 职责: 定义密码登录在密码校验通过后调用的二次校验钩子类型，以及它拒绝登录的两种错误。
// 关联文件:
//   internal/server/api/auth.go
//   internal/commercial/service_mfa.go
//   internal/commercial/fx_module.go
// 注意事项:
//   实现由商业模块以 fx 命名值 signin_second_factor 提供；没有提供或值为 nil 时，登录与上游完全一致。

package biz

import (
	"context"
	"errors"

	"github.com/looplj/axonhub/internal/ent"
)

var (
	// ErrSecondFactorRequired means the password matched but the request carried no second factor.
	ErrSecondFactorRequired = errors.New("second factor required")
	// ErrSecondFactorInvalid means the second factor was wrong or already used.
	ErrSecondFactorInvalid = errors.New("invalid second factor")
)

// SignInSecondFactor checks the second factor of a password sign-in once the password matched. It
// returns nil to let the user in, ErrSecondFactorRequired or ErrSecondFactorInvalid to refuse, and
// any other error when the check itself failed.
type SignInSecondFactor func(ctx context.Context, user *ent.User, totpCode, recoveryCode string) error

// 职责: 校验 axonhub 启动用的整张 fx 依赖图（server.AppOptions 加 main 自己的选项）不缺依赖、没有重复装饰。
// 关联文件:
//   cmd/axonhub/main.go
//   internal/server/server.go
//   internal/commercial/fx_module.go
// 注意事项:
//   fx.ValidateApp 只解析依赖、不调用构造函数和 Invoke，不需要配置文件、数据库或端口。

package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/server"
)

func TestAppGraphValidates(t *testing.T) {
	require.NoError(t, fx.ValidateApp(server.AppOptions(serverOptions()...)...))
}

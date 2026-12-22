// 职责: 提供商业化模块精确的 int64 微美元 (microUSD) 资金换算与舍入工具，避免浮点精度漂移。
// 关联文件:
//   internal/commercial/billing.go
//   internal/commercial/service_orders.go
//   internal/commercial/store_settlement.go

package commercial

import (
	"fmt"
	"math"
)

// MicroUSDPerUSD represents $1.00 in integer micro-USD units (1e6).
const MicroUSDPerUSD int64 = 1_000_000

const maxInt64Float = 0x1p63 // math.Exp2(63), exact float64 above math.MaxInt64

func roundClampInt64(v float64) int64 {
	if math.IsNaN(v) {
		return 0
	}
	r := math.Round(v)
	if r >= maxInt64Float {
		return math.MaxInt64
	}
	if r <= -maxInt64Float {
		return math.MinInt64
	}
	return int64(r)
}

// USDToMicro converts a float64 USD amount into rounded integer micro-USD, saturating on overflow.
func USDToMicro(usd float64) int64 {
	return roundClampInt64(usd * float64(MicroUSDPerUSD))
}

// MicroToUSD converts integer micro-USD into float64 USD for display/API output.
func MicroToUSD(micro int64) float64 {
	return float64(micro) / float64(MicroUSDPerUSD)
}

// ApplyMultiplier scales an integer micro-USD amount by a non-negative multiplier, saturating on overflow.
func ApplyMultiplier(micro int64, multiplier float64) int64 {
	if micro <= 0 || multiplier <= 0 || math.IsNaN(multiplier) {
		return 0
	}
	return roundClampInt64(float64(micro) * multiplier)
}

// MicroUSDToCNYCents converts micro-USD to integer CNY fen (cents), rounding up to at least 1 fen when > 0.
func MicroUSDToCNYCents(micro int64, cnyPerUSD float64) int64 {
	if micro <= 0 {
		return 0
	}
	if cnyPerUSD <= 0 || math.IsNaN(cnyPerUSD) {
		cnyPerUSD = defaultCNYPerUSD
	}
	return max(roundClampInt64(MicroToUSD(micro)*cnyPerUSD*100.0), 1)
}

// MicroUSDToUSDCents converts micro-USD to integer USD cents, rounding to at least 1 cent when > 0.
func MicroUSDToUSDCents(micro int64) int64 {
	if micro <= 0 {
		return 0
	}
	return max(roundClampInt64(MicroToUSD(micro)*100.0), 1)
}

// FormatCNYYuan formats integer CNY cents as "12.34".
func FormatCNYYuan(cents int64) string {
	return fmt.Sprintf("%.2f", float64(cents)/100.0)
}

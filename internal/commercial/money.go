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

// USDToMicro converts a float64 USD amount into rounded integer micro-USD.
func USDToMicro(usd float64) int64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) {
		return 0
	}
	return int64(math.Round(usd * float64(MicroUSDPerUSD)))
}

// MicroToUSD converts integer micro-USD into float64 USD for display/API output.
func MicroToUSD(micro int64) float64 {
	return float64(micro) / float64(MicroUSDPerUSD)
}

// ApplyMultiplier scales an integer micro-USD amount by a non-negative multiplier.
func ApplyMultiplier(micro int64, multiplier float64) int64 {
	if micro <= 0 || multiplier <= 0 || math.IsNaN(multiplier) || math.IsInf(multiplier, 0) {
		return 0
	}
	return int64(math.Round(float64(micro) * multiplier))
}

// MicroUSDToCNYCents converts micro-USD to integer CNY fen (cents), rounding up to at least 1 fen when > 0.
func MicroUSDToCNYCents(micro int64, cnyPerUSD float64) int64 {
	if micro <= 0 {
		return 0
	}
	if cnyPerUSD <= 0 {
		cnyPerUSD = defaultCNYPerUSD
	}
	cents := int64(math.Round(MicroToUSD(micro) * cnyPerUSD * 100.0))
	if cents < 1 {
		return 1
	}
	return cents
}

// MicroUSDToUSDCents converts micro-USD to integer USD cents, rounding to at least 1 cent when > 0.
func MicroUSDToUSDCents(micro int64) int64 {
	if micro <= 0 {
		return 0
	}
	cents := int64(math.Round(MicroToUSD(micro) * 100.0))
	if cents < 1 {
		return 1
	}
	return cents
}

// FormatCNYYuan formats integer CNY cents as "12.34".
func FormatCNYYuan(cents int64) string {
	return fmt.Sprintf("%.2f", float64(cents)/100.0)
}

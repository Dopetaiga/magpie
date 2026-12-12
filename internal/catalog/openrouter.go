package catalog

import (
	"strconv"
	"strings"
)

// OpenRouterPricing gives the base price in OpenRouter's model list format
// (USD per token as decimal strings), extended with input_cache_write_1h
// for a one-hour cache write. Prompt and completion include zero prices,
// while each cache rate appears only when positive.
func OpenRouterPricing(pr Price) map[string]string {
	out := map[string]string{"prompt": PerToken(pr.Input), "completion": PerToken(pr.Output)}
	if pr.CacheRead > 0 {
		out["input_cache_read"] = PerToken(pr.CacheRead)
	}
	if pr.CacheWrite > 0 {
		out["input_cache_write"] = PerToken(pr.CacheWrite)
	}
	if pr.CacheWrite1h > 0 {
		out["input_cache_write_1h"] = PerToken(pr.CacheWrite1h)
	}
	return out
}

// PerToken is a price of USD a million tokens as USD a token, written as
// a decimal: the decimal point moved, not the float divided, so $0.3 is
// "0.0000003" and not 2.9999999999999997e-07.
func PerToken(perMillion float64) string {
	s := strconv.FormatFloat(max(perMillion, 0), 'f', -1, 64)
	whole, frac, _ := strings.Cut(s, ".")
	if len(whole) < 7 {
		whole = strings.Repeat("0", 7-len(whole)) + whole
	}
	cut := len(whole) - 6
	whole, frac = strings.TrimLeft(whole[:cut], "0"), strings.TrimRight(whole[cut:]+frac, "0")
	if whole == "" {
		whole = "0"
	}
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

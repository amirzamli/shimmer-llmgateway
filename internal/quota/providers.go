package quota

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

func asFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v, true
		}
	}
	return 0, false
}

func parseResetAt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return 0, false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UnixMilli(), true
		}
		return 0, false
	}
	v, ok := asFloat(raw)
	if !ok {
		return 0, false
	}
	if v >= 0 && v < 1e11 {
		return int64(v * 1000), true
	}
	return int64(v), true
}

func parseDeepSeek(body []byte) (map[string]Window, error) {
	var payload struct {
		BalanceInfos []struct {
			Currency     string          `json:"currency"`
			TotalBalance json.RawMessage `json:"total_balance"`
		} `json:"balance_infos"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	firstUSD, firstCNY := -1, -1
	for i := range payload.BalanceInfos {
		switch payload.BalanceInfos[i].Currency {
		case "USD":
			if firstUSD == -1 {
				firstUSD = i
			}
		case "CNY":
			if firstCNY == -1 {
				firstCNY = i
			}
		}
	}
	idx := firstUSD
	if idx == -1 {
		idx = firstCNY
	}
	if idx == -1 {
		return nil, errNoQuotaData
	}
	total, ok := asFloat(payload.BalanceInfos[idx].TotalBalance)
	if !ok {
		return nil, errNoQuotaData
	}
	symbol := "$"
	if payload.BalanceInfos[idx].Currency == "CNY" {
		symbol = "¥"
	}
	return map[string]Window{
		"credits_balance": {ValueLabel: fmt.Sprintf("%s%.2f", symbol, total)},
	}, nil
}

type openCodeUsageWindow struct {
	Percent  json.RawMessage `json:"percent"`
	ResetsAt json.RawMessage `json:"resetsAt"`
}

func parseOpenCodeGo(body []byte) (map[string]Window, error) {
	var payload struct {
		Usage struct {
			Rolling openCodeUsageWindow `json:"rolling"`
			Weekly  openCodeUsageWindow `json:"weekly"`
			Monthly openCodeUsageWindow `json:"monthly"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	windows := map[string]Window{}
	for _, e := range []struct {
		key string
		w   openCodeUsageWindow
	}{
		{"5h", payload.Usage.Rolling},
		{"weekly", payload.Usage.Weekly},
		{"monthly", payload.Usage.Monthly},
	} {
		p, ok := asFloat(e.w.Percent)
		if !ok {
			continue
		}
		reset, okReset := parseResetAt(e.w.ResetsAt)
		if !okReset {
			continue
		}
		used := math.Max(0, math.Min(100, p))
		windows[e.key] = Window{UsedPercent: &used, ResetAt: &reset}
	}
	if len(windows) == 0 {
		return nil, errOpenCodeUsage
	}
	return windows, nil
}

type chatGPTUsageWindow struct {
	UsedPercent       json.RawMessage `json:"used_percent"`
	LimitWindowSecond json.RawMessage `json:"limit_window_seconds"`
	ResetAt           json.RawMessage `json:"reset_at"`
}

func parseChatGPT(body []byte) (map[string]Window, error) {
	var payload struct {
		RateLimit struct {
			Primary   chatGPTUsageWindow `json:"primary_window"`
			Secondary chatGPTUsageWindow `json:"secondary_window"`
			Tertiary  chatGPTUsageWindow `json:"tertiary_window"`
		} `json:"rate_limit"`
		Credits struct {
			Balance json.RawMessage `json:"balance"`
		} `json:"credits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}

	windows := map[string]Window{}
	addWindow := func(key string, raw chatGPTUsageWindow) {
		percent, ok := asFloat(raw.UsedPercent)
		if !ok {
			return
		}
		used := math.Max(0, math.Min(100, percent))
		window := Window{UsedPercent: &used}
		if seconds, ok := asFloat(raw.LimitWindowSecond); ok && seconds >= 0 {
			windowSeconds := int64(seconds)
			window.WindowSeconds = &windowSeconds
		}
		if reset, ok := parseResetAt(raw.ResetAt); ok {
			window.ResetAt = &reset
		}
		windows[key] = window
	}
	addWindow("5h", payload.RateLimit.Primary)
	addWindow("weekly", payload.RateLimit.Secondary)
	addWindow("monthly", payload.RateLimit.Tertiary)
	if balance, ok := quotaValueLabel(payload.Credits.Balance); ok {
		windows["credits_balance"] = Window{ValueLabel: balance}
	}
	if len(windows) == 0 {
		return nil, errNoQuotaData
	}
	return windows, nil
}

func quotaValueLabel(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		return s, s != ""
	}
	v, ok := asFloat(raw)
	if !ok {
		return "", false
	}
	return strconv.FormatFloat(v, 'f', -1, 64), true
}

func parseOpenRouter(body []byte) (map[string]Window, error) {
	var payload struct {
		Data struct {
			TotalCredits json.RawMessage `json:"total_credits"`
			TotalUsage   json.RawMessage `json:"total_usage"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	w := Window{}
	if credits, ok := asFloat(payload.Data.TotalCredits); ok {
		if usage, okUsage := asFloat(payload.Data.TotalUsage); okUsage {
			remaining := math.Max(0, credits-usage)
			w.ValueLabel = fmt.Sprintf("$%.2f left · $%.2f spent", remaining, usage)
		}
	}
	return map[string]Window{"credits": w}, nil
}

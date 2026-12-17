package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultFXCacheTTL   = 10 * time.Minute
	fallbackUSDTCNYRate = 7.0
)

// FXRateProvider 提供轻量 USDT/CNY 汇率换算（支持固定覆盖 + 三源免费接口 10 分钟缓存 + 断网容灾）。
type FXRateProvider struct {
	fixedCNYRate float64
	httpClient   *http.Client
	cacheTTL     time.Duration
	sources      []fxSource

	mu         sync.Mutex
	cachedRate float64
	cachedAt   time.Time
	cachedFrom string
}

type fxSource struct {
	name  string
	url   string
	parse func([]byte) (float64, error)
}

// NewFXRateProvider 构造汇率服务（fixedCNYRate > 0 时固定按该汇率，0 网络请求）。
func NewFXRateProvider(fixedCNYRate float64, httpClient *http.Client) *FXRateProvider {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 6 * time.Second}
	}
	return &FXRateProvider{
		fixedCNYRate: fixedCNYRate,
		httpClient:   httpClient,
		cacheTTL:     defaultFXCacheTTL,
		sources: []fxSource{
			{
				name: "coingecko",
				url:  "https://api.coingecko.com/api/v3/simple/price?ids=tether&vs_currencies=cny",
				parse: func(body []byte) (float64, error) {
					var res struct {
						Tether struct {
							CNY float64 `json:"cny"`
						} `json:"tether"`
					}
					if err := json.Unmarshal(body, &res); err != nil {
						return 0, err
					}
					return res.Tether.CNY, nil
				},
			},
			{
				name: "open-er-api",
				url:  "https://open.er-api.com/v6/latest/USD",
				parse: func(body []byte) (float64, error) {
					var res struct {
						Rates map[string]float64 `json:"rates"`
					}
					if err := json.Unmarshal(body, &res); err != nil {
						return 0, err
					}
					return res.Rates["CNY"], nil
				},
			},
			{
				name: "okx-c2c",
				url:  "https://www.okx.com/v3/c2c/tradingOrders/books?quoteCurrency=CNY&baseCurrency=USDT&side=sell&paymentMethod=all&userType=all&showTrade=false&receivingAds=false&noUser=false",
				parse: func(body []byte) (float64, error) {
					var res struct {
						Data struct {
							Sell []struct {
								Price string `json:"price"`
							} `json:"sell"`
						} `json:"data"`
					}
					if err := json.Unmarshal(body, &res); err != nil {
						return 0, err
					}
					if len(res.Data.Sell) == 0 {
						return 0, fmt.Errorf("okx sell list empty")
					}
					return strconv.ParseFloat(strings.TrimSpace(res.Data.Sell[0].Price), 64)
				},
			},
		},
	}
}

// GetUSDTCNYRate 获取当前 1 USDT 对应的 CNY 汇率（优先固定值 -> 10 分钟缓存 -> 三源级联拉取 -> Stale 缓存兜底）。
func (p *FXRateProvider) GetUSDTCNYRate(ctx context.Context) (float64, string) {
	if p.fixedCNYRate > 0 {
		return p.fixedCNYRate, "fixed"
	}

	now := time.Now()
	p.mu.Lock()
	if p.cachedRate > 0 && now.Sub(p.cachedAt) < p.cacheTTL {
		r, src := p.cachedRate, p.cachedFrom
		p.mu.Unlock()
		return r, src
	}
	staleRate, staleSrc := p.cachedRate, p.cachedFrom
	p.mu.Unlock()

	for _, src := range p.sources {
		rate, err := p.fetchOne(ctx, src)
		// 合理性护栏：USDT/CNY 在 4.0 ~ 12.0 之间，防止异常脏数据污染定价
		if err == nil && rate >= 4.0 && rate <= 12.0 {
			p.mu.Lock()
			p.cachedRate = rate
			p.cachedAt = time.Now()
			p.cachedFrom = src.name
			p.mu.Unlock()
			return rate, src.name
		}
	}

	// 三源全部暂时异常时沿用旧缓存，保障下单永不中断
	if staleRate > 0 {
		return staleRate, staleSrc + ":stale"
	}
	return fallbackUSDTCNYRate, "fallback"
}

func (p *FXRateProvider) fetchOne(ctx context.Context, src fxSource) (float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "uwatch/1.0")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return 0, err
	}
	return src.parse(body)
}

// ConvertFiatToCryptoMicro 将法币金额（CNY / USD / USDT / USDC）换算为稳定币 micro 整数。
// - USD / USDT / USDC：1:1 原值返回（0 网络请求）；
// - CNY：按 USDT/CNY 汇率除算并四舍五入至 2 位小数（0.01 USDT，如 107.66 ÷ 6.70 = 16.07 USDT）。
func (p *FXRateProvider) ConvertFiatToCryptoMicro(
	ctx context.Context,
	fiat string,
	fiatMicro int64,
	explicitRate float64,
) (cryptoMicro int64, normFiat string, usedRate float64, err error) {
	normFiat = strings.ToUpper(strings.TrimSpace(fiat))
	if normFiat == "" {
		normFiat = "USD"
	}
	if fiatMicro <= 0 {
		return 0, normFiat, 0, fmt.Errorf("订单金额必须大于 0")
	}

	switch normFiat {
	case "USD", "USDT", "USDC":
		if explicitRate > 0 && explicitRate != 1.0 {
			return roundMicroTo2Decimals(float64(fiatMicro) / explicitRate), normFiat, explicitRate, nil
		}
		return fiatMicro, normFiat, 1.0, nil
	case "CNY", "RMB":
		normFiat = "CNY"
		rate := explicitRate
		if rate <= 0 {
			rate, _ = p.GetUSDTCNYRate(ctx)
		}
		if rate <= 0 {
			return 0, normFiat, 0, fmt.Errorf("无法获取有效的 USDT/CNY 汇率")
		}
		return roundMicroTo2Decimals(float64(fiatMicro) / rate), normFiat, rate, nil
	default:
		if explicitRate > 0 {
			return roundMicroTo2Decimals(float64(fiatMicro) / explicitRate), normFiat, explicitRate, nil
		}
		return 0, normFiat, 0, fmt.Errorf("暂仅支持 CNY / USD / USDT / USDC 计价，不支持法币: %s", fiat)
	}
}

func roundMicroTo2Decimals(rawMicro float64) int64 {
	// 按 0.01 USDT (10_000 micro) 四舍五入，确保链上展示简洁（如 16.07）
	cents := int64(math.Round(rawMicro / 10_000.0))
	if cents < 1 {
		cents = 1
	}
	return cents * 10_000
}

package policy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Price is an alias's worst case over its LiteLLM deployments, per token:
// input, a cached prompt token's (the input rate where a deployment
// publishes no cache-read rate), output (the higher of the output and
// reasoning rates) and the largest output limit (0 = none published).
// Costs are LiteLLM's USD prices booked 1:1 as EUR.
type Price struct {
	In        float64
	CacheRead float64
	Out       float64
	MaxOutput int
	// Window is the alias's context window in tokens, 0 when no
	// deployment reports one: the smallest across the alias's
	// deployments, because the router may serve any of them.
	Window int
	// Model is the exact model the alias's deployments name, sorted and
	// joined by " or " where they name more than one, since the router
	// may serve any; "" where none names one.
	Model string
	// InFlight bounds the calls in flight of each provider account the
	// alias's deployments call with (model_info provider_account and
	// calls_in_flight), nil when none names a bound. The router may serve
	// any deployment, so a call counts against every account named here,
	// and an account's bound is the smallest any deployment of the table
	// names for it, whichever alias the deployment serves.
	InFlight map[string]int

	inSet, cacheSet bool // parsing: an input, a cache-read rate was seen
}

// PriceBook reads prices from LiteLLM's GET /model/info, the figures
// LiteLLM bills with, and keeps them for TTL.
type PriceBook struct {
	BaseURL   string
	MasterKey string
	HTTP      *http.Client // nil = 10 s timeout
	TTL       time.Duration

	mu       sync.Mutex
	prices   map[string]Price
	unpriced map[string]bool
	rates    map[string]CreditRate
	at       time.Time
}

// PriceTTL is how long a fetched price table is used. While refreshes
// fail, the old table is used for up to PriceStaleAfter TTLs, then every
// call is refused.
const (
	PriceTTL        = 5 * time.Minute
	PriceStaleAfter = 3
)

// Price is alias's worst-case price. An alias LiteLLM cannot price (a
// deployment without an input or output rate) is an error: callers refuse
// the call.
func (b *PriceBook) Price(ctx context.Context, alias string) (Price, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return Price{}, err
	}
	p, ok := b.prices[alias]
	if !ok {
		if b.unpriced[alias] {
			return Price{}, fmt.Errorf("LiteLLM cannot price every deployment of %q", alias)
		}
		return Price{}, fmt.Errorf("LiteLLM has no model %q", alias)
	}
	return p, nil
}

// load refreshes the table when it is older than the TTL; the caller holds
// b.mu.
func (b *PriceBook) load(ctx context.Context) error {
	ttl := b.TTL
	if ttl == 0 {
		ttl = PriceTTL
	}
	if b.prices != nil && time.Since(b.at) < ttl {
		return nil
	}
	prices, unpriced, rates, err := b.fetch(ctx)
	switch {
	case err == nil:
		b.prices, b.unpriced, b.rates, b.at = prices, unpriced, rates, time.Now()
	case b.prices == nil:
		return fmt.Errorf("LiteLLM prices: %w", err)
	case time.Since(b.at) >= PriceStaleAfter*ttl:
		return fmt.Errorf("LiteLLM prices: %w; the table from %s is too old to use", err, b.at.Format(time.RFC3339))
	default:
		log.Printf("LiteLLM prices: %v; keeping the table from %s", err, b.at.Format(time.RFC3339))
	}
	return nil
}

func (b *PriceBook) fetch(ctx context.Context) (map[string]Price, map[string]bool, map[string]CreditRate, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.BaseURL+"/model/info", nil)
	if err != nil {
		return nil, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+b.MasterKey)
	client := b.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, nil, nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, nil, nil, fmt.Errorf("GET /model/info: status %d", res.StatusCode)
	}
	return parseModelInfo(body)
}

func parseModelInfo(body []byte) (map[string]Price, map[string]bool, map[string]CreditRate, error) {
	var info struct {
		Data []struct {
			ModelName     string                     `json:"model_name"`
			ModelInfo     map[string]json.RawMessage `json:"model_info"`
			LiteLLMParams struct {
				Model         string `json:"model"`
				DataResidency string `json:"data_residency"`
			} `json:"litellm_params"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, nil, nil, fmt.Errorf("GET /model/info: %w", err)
	}
	prices, unpriced, rates := map[string]Price{}, map[string]bool{}, map[string]CreditRate{}
	named := map[string]map[string]bool{}
	accounts, bounds := map[string]map[string]bool{}, map[string]int{}
	for _, d := range info.Data {
		if rate, ok, err := deploymentCredits(d.ModelInfo); err != nil {
			log.Printf("LiteLLM prices: the deployment %q has no credit rate: %v", d.LiteLLMParams.Model, err)
		} else if ok {
			rates[d.LiteLLMParams.Model] = rate
		}
		dp, err := deploymentPrice(d.ModelInfo, d.LiteLLMParams.DataResidency != "")
		var account string
		var bound int
		if err == nil {
			account, bound, err = deploymentAccount(d.ModelInfo)
		}
		if err != nil {
			log.Printf("LiteLLM prices: a deployment of %q is unpriced: %v", d.ModelName, err)
			unpriced[d.ModelName] = true
			continue
		}
		if m := d.LiteLLMParams.Model; m != "" {
			if named[d.ModelName] == nil {
				named[d.ModelName] = map[string]bool{}
			}
			named[d.ModelName][m] = true
		}
		if account != "" {
			if accounts[d.ModelName] == nil {
				accounts[d.ModelName] = map[string]bool{}
			}
			accounts[d.ModelName][account] = true
		}
		if was, ok := bounds[account]; bound > 0 && ok && was != bound {
			log.Printf("LiteLLM prices: deployments of provider account %q bound its calls in flight at %d and %d; the smaller holds", account, was, bound)
		}
		if was, ok := bounds[account]; bound > 0 && (!ok || bound < was) {
			bounds[account] = bound
		}
		p := prices[d.ModelName]
		p.In = max(p.In, dp.In)
		p.CacheRead = max(p.CacheRead, dp.CacheRead)
		p.Out = max(p.Out, dp.Out)
		p.MaxOutput = max(p.MaxOutput, dp.MaxOutput)
		switch {
		case dp.Window > 0 && p.Window > 0:
			p.Window = min(p.Window, dp.Window)
		case dp.Window > 0:
			p.Window = dp.Window
		}
		prices[d.ModelName] = p
	}
	for alias, set := range named {
		p := prices[alias]
		p.Model = strings.Join(slices.Sorted(maps.Keys(set)), " or ")
		prices[alias] = p
	}
	for alias, set := range accounts {
		p := prices[alias]
		for account := range set {
			if n := bounds[account]; n > 0 {
				if p.InFlight == nil {
					p.InFlight = map[string]int{}
				}
				p.InFlight[account] = n
			}
		}
		prices[alias] = p
	}
	for alias := range unpriced {
		delete(prices, alias)
	}
	return prices, unpriced, rates, nil
}

// CreditRateOf is the credit rate of deployment, the model LiteLLM names
// in litellm_params.model ("provider/model"); false when its model_info
// sets none, so no credits can be derived from its tokens.
func (b *PriceBook) CreditRateOf(ctx context.Context, deployment string) (CreditRate, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return CreditRate{}, false, err
	}
	r, ok := b.rates[deployment]
	return r, ok, nil
}

// deploymentCredits is the credit rate a deployment's model_info sets in
// credit_input, credit_cached and credit_output; false when it sets none.
// A rate that sets only some of the three, or one that is no number or is
// negative, is an error.
func deploymentCredits(mi map[string]json.RawMessage) (CreditRate, bool, error) {
	var r CreditRate
	set := 0
	for k, to := range map[string]*float64{"credit_input": &r.Input, "credit_cached": &r.Cached, "credit_output": &r.Output} {
		raw, ok := mi[k]
		if !ok || string(raw) == "null" {
			continue
		}
		v, err := number(raw)
		if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return CreditRate{}, false, fmt.Errorf("%s %s is no credit rate", k, raw)
		}
		*to = v
		set++
	}
	switch set {
	case 0:
		return CreditRate{}, false, nil
	case 3:
		return r, true, nil
	}
	return CreditRate{}, false, errors.New("credit_input, credit_cached and credit_output are set together")
}

// deploymentAccount is the provider account a deployment calls with and
// the account's bound on calls in flight, 0 for none: model_info's
// provider_account and calls_in_flight, which LiteLLM passes through.
// A bound that is no whole number, or names no account, is an error.
func deploymentAccount(mi map[string]json.RawMessage) (string, int, error) {
	var account string
	if raw, ok := mi["provider_account"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &account); err != nil {
			return "", 0, fmt.Errorf("provider_account: %w", err)
		}
	}
	raw, ok := mi["calls_in_flight"]
	if !ok || string(raw) == "null" {
		return account, 0, nil
	}
	n, err := number(raw)
	if err != nil || n < 0 || n != math.Trunc(n) || n > math.MaxInt32 {
		return "", 0, fmt.Errorf("calls_in_flight %s is no whole number of calls", raw)
	}
	if n > 0 && account == "" {
		return "", 0, errors.New("calls_in_flight names no provider_account it bounds")
	}
	return account, int(n), nil
}

// deploymentPrice is one deployment's worst case over every per-token rate
// LiteLLM can bill a text call through the gateway with: the base,
// long-context (*_above_*_tokens), service-tier, cache-write,
// tiered_pricing and off_peak_pricing rates, and apart the cache-read rate.
// An OpenAI deployment's rates no gateway call reaches are out
// (openAIUnbilled); residency says whether the deployment sets
// data_residency. Any other cost field carrying a value (per query,
// second, image, character, ...) is a charge the hold cannot bound, and so
// is any cost multiplier (regional uplifts): the deployment counts as
// unpriced.
func deploymentPrice(mi map[string]json.RawMessage, residency bool) (Price, error) {
	var p Price
	openai := string(mi["litellm_provider"]) == `"openai"`
	// the window's two fields, kept apart until the walk ends: the map's
	// order is random, and the input cap wins over the legacy total
	var input, total int
	for k, raw := range mi {
		if string(raw) == "null" || openai && openAIUnbilled(k, residency) {
			continue
		}
		switch {
		case k == "max_output_tokens":
			n, err := number(raw)
			if err != nil {
				return Price{}, fmt.Errorf("%s: %w", k, err)
			}
			p.MaxOutput = int(n)
		case k == "max_input_tokens", k == "max_tokens":
			// a value that is no number leaves the window unset; it
			// cannot unprice the deployment
			if n, err := number(raw); err == nil {
				if k == "max_input_tokens" {
					input = int(n)
				} else {
					total = int(n)
				}
			}
		case k == "tiered_pricing":
			var tiers []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &tiers); err != nil {
				return Price{}, fmt.Errorf("%s: %w", k, err)
			}
			for _, tier := range tiers {
				for tk, traw := range tier {
					if tk == "range" || string(traw) == "null" {
						continue
					}
					if err := p.addRate(tk, traw); err != nil {
						return Price{}, fmt.Errorf("tiered_pricing: %w", err)
					}
				}
			}
		case k == "off_peak_pricing":
			var offPeak map[string]json.RawMessage
			if err := json.Unmarshal(raw, &offPeak); err != nil {
				return Price{}, fmt.Errorf("%s: %w", k, err)
			}
			for rate, oraw := range offPeak {
				if rate == "windows" || rate == "hours_utc" || rate == "weekday_timezone" || string(oraw) == "null" {
					continue
				}
				if err := p.addRate(rate, oraw); err != nil {
					return Price{}, fmt.Errorf("off_peak_pricing: %w", err)
				}
			}
		case k == "pricing_overrides":
			// LiteLLM's names of the rates the deployment sets itself; the
			// rates stand in their own fields.
			var names []string
			if err := json.Unmarshal(raw, &names); err != nil {
				return Price{}, fmt.Errorf("%s: %w", k, err)
			}
		case strings.Contains(k, "multiplier"):
			return Price{}, fmt.Errorf("unbounded multiplier %s", k)
		case strings.Contains(k, "cost") || strings.Contains(k, "pric"):
			if err := p.addRate(k, raw); err != nil {
				return Price{}, err
			}
		}
	}
	if p.Out <= 0 || !p.inSet {
		return Price{}, errors.New("no input or output price")
	}
	if !p.cacheSet {
		p.CacheRead = p.In
	}
	p.Window = cmp.Or(input, total)
	p.inSet, p.cacheSet = false, false
	return p, nil
}

// openAIUnbilled reports an OpenAI rate no call through the gateway is
// billed at: a service tier's (flex, priority, ultrafast) and the batch
// API's, which take service_tier or a batch; extended cache retention's
// (above_12hr), which takes prompt_cache_retention; a web search's, which
// takes web_search_options; and the regional uplift of a deployment
// without data_residency. The gateway forwards none of these options
// (forwardedFields).
func openAIUnbilled(k string, residency bool) bool {
	for _, suffix := range []string{"_flex", "_priority", "_ultrafast", "_batches"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return strings.Contains(k, "_above_12hr") || k == "search_context_cost_per_query" ||
		!residency && strings.HasPrefix(k, "regional_processing_uplift_multiplier_")
}

func (p *Price) addRate(k string, raw json.RawMessage) error {
	var input, cache, output bool
	switch {
	case strings.HasPrefix(k, "cache_read_input_token_cost"):
		cache = true
	case strings.HasPrefix(k, "input_cost_per_token"), strings.HasPrefix(k, "cache_creation_input_token_cost"):
		input = true
	case strings.HasPrefix(k, "output_cost_per_token"), strings.HasPrefix(k, "output_cost_per_reasoning_token"):
		output = true
	default:
		return fmt.Errorf("unrecognised cost field %s", k)
	}
	v, err := number(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", k, err)
	}
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("%s: %v", k, v)
	}
	if input {
		p.In, p.inSet = max(p.In, v), true
	}
	if cache {
		p.CacheRead, p.cacheSet = max(p.CacheRead, v), true
	}
	if output {
		p.Out = max(p.Out, v)
	}
	return nil
}

// number reads a JSON number or a string holding one: LiteLLM's
// /model/info writes some rates (an OpenAI deployment's long-context
// tiers, max_output_tokens) as strings.
func number(raw json.RawMessage) (float64, error) {
	var v float64
	if err := json.Unmarshal(raw, &v); err == nil {
		return v, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return 0, err
	}
	return strconv.ParseFloat(s, 64)
}

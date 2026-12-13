package catalog

import "encoding/json"

// Rates are in dollars per million tokens.
type Rates struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

// Vote on the whole card so a model never mixes prices from different offers.
type Cost struct {
	Rates
	LongContext struct {
		InputThreshold int `json:"inputThreshold"`
		Rates
	} `json:"longContext,omitzero"`
}

type catalogRates struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  float64  `json:"cache_read"`
	CacheWrite float64  `json:"cache_write"`
}

func (r catalogRates) rates() (Rates, bool) {
	if r.Input == nil || r.Output == nil || *r.Input < 0 || *r.Output < 0 || r.CacheRead < 0 || r.CacheWrite < 0 {
		return Rates{}, false
	}
	return Rates{*r.Input, *r.Output, r.CacheRead, r.CacheWrite}, true
}

func parseCost(raw json.RawMessage) *Cost {
	var row struct {
		catalogRates
		Tiers []json.RawMessage `json:"tiers"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &row) != nil {
		return nil
	}
	rates, ok := row.rates()
	if !ok {
		return nil
	}
	cost := &Cost{Rates: rates}
	// The client supports one context threshold. Use the first price change.
	for _, data := range row.Tiers {
		var tier struct {
			catalogRates
			Tier struct {
				Type string `json:"type"`
				Size int    `json:"size"`
			} `json:"tier"`
		}
		if json.Unmarshal(data, &tier) != nil || tier.Tier.Type != "context" || tier.Tier.Size <= 0 {
			continue
		}
		if prev := cost.LongContext.InputThreshold; prev != 0 && prev <= tier.Tier.Size {
			continue
		}
		if rates, ok := tier.rates(); ok {
			cost.LongContext.InputThreshold = tier.Tier.Size
			cost.LongContext.Rates = rates
		}
	}
	return cost
}

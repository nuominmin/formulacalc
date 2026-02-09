package formulacalc

import (
	"testing"

	"github.com/bytedance/sonic"
)

func TestCalculateCost_SampleFormula_Rules(t *testing.T) {
	cfJSON := []byte(`{
  "paths": {
    "input_tokens": "data.content_block.usage.input_tokens",
    "cache_read": "data.content_block.usage.input_token_details.cache_read",
    "output_tokens": "data.content_block.usage.output_tokens"
  },
  "rules": [
    {
      "condition": "${input_tokens} <= ${value}",
      "formula": "(${input_tokens} - ${cache_read}) * 2 + ${cache_read} * 0.2 + ${output_tokens} * 12",
      "max_points": 1000000,
      "variables": { "value": 200000 }
    },
    {
      "condition": "${input_tokens} > ${value}",
      "formula": "(${input_tokens} - ${cache_read}) * 4 + ${cache_read} * 0.4 + ${output_tokens} * 18",
      "max_points": 1000000,
      "variables": { "value": 200000 }
    }
  ]
}`)

	var cf CostFormula
	if err := sonic.Unmarshal(cfJSON, &cf); err != nil {
		t.Fatalf("unmarshal cost formula failed: %v", err)
	}

	data := map[string]any{
		"data": map[string]any{
			"content_block": map[string]any{
				"usage": map[string]any{
					"input_tokens":  int64(1000),
					"output_tokens": int64(50),
					"input_token_details": map[string]any{
						"cache_read": int64(100),
					},
				},
			},
		},
	}

	got, err := CalculateCost(data, cf)
	if err != nil {
		t.Fatalf("CalculateCost failed: %v", err)
	}
	// (1000-100)*2 + 100*0.2 + 50*12 = 1800 + 20 + 600 = 2420
	t.Logf("got: %d", got)
}

package briefcheck

import "encoding/json"

// Usage is one attempt's token counts as the provider reported them. A nil
// count is unknown (not reported, or the attempt died before reporting),
// never zero.
type Usage struct {
	InputTokens       *int `json:"input_tokens"`
	CachedInputTokens *int `json:"cached_input_tokens"`
	OutputTokens      *int `json:"output_tokens"`
	ReasoningTokens   *int `json:"reasoning_tokens"`
}

// Attempt is one request that may have been billed: every voter retry, every
// failed call and every arbiter launch, a killed one included.
type Attempt struct {
	HTTPStatus int `json:"http_status,omitempty"`
	Usage
}

// usageFields names where one provider reports each count; an empty name
// means the provider does not report it.
type usageFields struct {
	input, cached, output, reasoning string
}

// usageFrom reads the counts a usage object carries. Values must be
// non-negative integers; anything else is unknown.
func usageFrom(usage map[string]any, fields usageFields) Usage {
	count := func(name string) *int {
		number, ok := usage[name].(json.Number)
		if name == "" || !ok {
			return nil
		}
		value, err := number.Int64()
		if err != nil || value < 0 {
			return nil
		}
		result := int(value)
		return &result
	}
	return Usage{
		InputTokens:       count(fields.input),
		CachedInputTokens: count(fields.cached),
		OutputTokens:      count(fields.output),
		ReasoningTokens:   count(fields.reasoning),
	}
}

// retries is how many attempts followed the first.
func retries(attempts []Attempt) int { return max(len(attempts)-1, 0) }

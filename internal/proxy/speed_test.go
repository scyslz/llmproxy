package proxy

import "testing"

func TestTokensPerSec(t *testing.T) {
	cases := []struct {
		name                       string
		stream                     bool
		completion, durMS, firstMS int
		want                       float64
	}{
		{"normal stream", true, 100, 2000, 200, 55.6},
		{"same millisecond window", true, 5, 1000, 1000, 5000},
		{"negative window clamped to 1ms", true, 5, 900, 1000, 5000},
		{"non-stream", false, 100, 2000, 200, 0},
		{"no completion tokens", true, 0, 2000, 200, 0},
		{"no first token", true, 100, 2000, 0, 0},
	}
	for _, tc := range cases {
		if got := tokensPerSec(tc.stream, tc.completion, tc.durMS, tc.firstMS); got != tc.want {
			t.Errorf("%s: tokensPerSec = %v, want %v", tc.name, got, tc.want)
		}
	}
}

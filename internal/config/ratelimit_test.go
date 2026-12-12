package config

import (
	"strings"
	"testing"
	"time"
)

// AC-auth-hardening-8: auth.rate_limit accepts off and a mapping, defaults to
// 20, 5 minutes and no shared address, and refuses what is wrong with an error
// naming the key.
func TestRateLimitLoads(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       RateLimitSpec
	}{
		{"absent", "auth:\n  mode: \"off\"\n", RateLimitSpec{Failures: 20, Window: 5 * time.Minute}},
		{"off", "auth:\n  rate_limit: off\n", RateLimitSpec{Off: true, Failures: 20, Window: 5 * time.Minute}},
		{"partial", "auth:\n  rate_limit:\n    failures: 3\n", RateLimitSpec{Failures: 3, Window: 5 * time.Minute}},
		{"full", "auth:\n  rate_limit:\n    failures: 100000\n    window: 24h\n    shared_addresses: [192.0.2.7, 198.51.100.0/24]\n",
			RateLimitSpec{Failures: 100000, Window: 24 * time.Hour, SharedAddresses: []string{"192.0.2.7", "198.51.100.0/24"}}},
		{"lower bounds", "auth:\n  rate_limit: {failures: 1, window: 1s}\n", RateLimitSpec{Failures: 1, Window: time.Second}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := loadAuthYAML(t, c.yaml)
			if err != nil {
				t.Fatal(err)
			}
			got := cfg.Auth.RateLimit
			if got.Off != c.want.Off || got.Failures != c.want.Failures || got.Window != c.want.Window ||
				strings.Join(got.SharedAddresses, ",") != strings.Join(c.want.SharedAddresses, ",") {
				t.Errorf("RateLimit = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestRateLimitRefusals(t *testing.T) {
	cases := map[string]string{
		"on":             "auth:\n  rate_limit: \"on\"\n",
		"false":          "auth:\n  rate_limit: false\n",
		"zero scalar":    "auth:\n  rate_limit: 0\n",
		"Off":            "auth:\n  rate_limit: Off\n",
		"zero failures":  "auth:\n  rate_limit: {failures: 0}\n",
		"negative":       "auth:\n  rate_limit: {failures: -1}\n",
		"huge failures":  "auth:\n  rate_limit: {failures: 100001}\n",
		"text failures":  "auth:\n  rate_limit: {failures: many}\n",
		"bad duration":   "auth:\n  rate_limit: {window: soon}\n",
		"short window":   "auth:\n  rate_limit: {window: 500ms}\n",
		"long window":    "auth:\n  rate_limit: {window: 25h}\n",
		"slash zero":     "auth:\n  rate_limit: {shared_addresses: [0.0.0.0/0]}\n",
		"slash zero v6":  "auth:\n  rate_limit: {shared_addresses: [\"::/0\"]}\n",
		"bad address":    "auth:\n  rate_limit: {shared_addresses: [not-an-ip]}\n",
		"unknown subkey": "auth:\n  rate_limit: {failure: 3}\n",
		"a list":         "auth:\n  rate_limit: [20]\n",
	}
	for name, y := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadAuthYAML(t, y)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), "rate_limit") {
				t.Errorf("the error does not name auth.rate_limit: %v", err)
			}
		})
	}
}

// A hand-built AuthConfig (the tests of other packages, an embedder) leaves the
// numbers at zero: that is the default, not an error; a negative one is.
func TestValidateRateLimitSpec(t *testing.T) {
	if err := ValidateAuth(AuthConfig{Mode: "off"}); err != nil {
		t.Errorf("a zero RateLimit must validate: %v", err)
	}
	if err := ValidateAuth(AuthConfig{Mode: "off", RateLimit: RateLimitSpec{Failures: -2}}); err == nil {
		t.Error("a negative failures validated")
	}
	if err := ValidateAuth(AuthConfig{Mode: "off", RateLimit: RateLimitSpec{SharedAddresses: []string{"10.0.0.0/0"}}}); err == nil {
		t.Error("a /0 shared address validated")
	}
}

func TestRateLimitIsInTheDefaultConfig(t *testing.T) {
	rl := Default().Auth.RateLimit
	if rl.Off || rl.Failures != DefaultRateLimitFailures || rl.Window != DefaultRateLimitWindow {
		t.Errorf("Default().Auth.RateLimit = %+v", rl)
	}
}

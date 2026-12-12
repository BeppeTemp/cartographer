package auth

import (
	"net/netip"
	"testing"
)

// AC-auth-hardening-9: loopback, a listed shared address and a trusted proxy
// peer are exempt; an address next to a listed one is not.
func TestRateLimitExempt(t *testing.T) {
	shared, err := ParseAddressList("shared_addresses", []string{"192.0.2.0/30", "2001:db8::/64"})
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := ParseTrustedAddresses([]string{"198.51.100.9"})
	if err != nil {
		t.Fatal(err)
	}
	rl := RateLimit{Failures: 20, Shared: shared}
	proxy := &ProxyConfig{Trusted: trusted}
	cases := []struct {
		addr   string
		proxy  *ProxyConfig
		exempt bool
	}{
		{"127.0.0.1", nil, true},
		{"127.9.9.9", nil, true},
		{"::1", nil, true},
		{"::ffff:127.0.0.1", nil, true},
		{"192.0.2.1", nil, true},
		{"::ffff:192.0.2.2", nil, true},
		{"192.0.2.4", nil, false}, // next to the listed /30
		{"2001:db8::7", nil, true},
		{"2001:db8:0:1::7", nil, false},
		{"198.51.100.9", proxy, true},
		{"198.51.100.9", nil, false},
		{"198.51.100.10", proxy, false},
		{"203.0.113.5", proxy, false},
	}
	for _, c := range cases {
		if got := rl.exempt(netip.MustParseAddr(c.addr), c.proxy); got != c.exempt {
			t.Errorf("exempt(%s, proxy=%v) = %v, want %v", c.addr, c.proxy != nil, got, c.exempt)
		}
	}
}

func TestSetRateLimitIsStoredOnTheStore(t *testing.T) {
	ts := NewScopedTokenStore(nil)
	if got := ts.RateLimitConfig(); got.Failures != DefaultRateLimitFailures || got.Window != DefaultRateLimitWindow || got.Off {
		t.Errorf("an unconfigured store = %+v, want the defaults", got)
	}
	shared := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	ts.SetRateLimit(RateLimit{Failures: 3, Window: 1, Shared: shared})
	shared[0] = netip.MustParsePrefix("10.0.0.0/8") // the caller's slice is not shared
	if got := ts.RateLimitConfig(); got.Failures != 3 || got.Shared[0].String() != "192.0.2.0/24" {
		t.Errorf("RateLimitConfig = %+v", got)
	}
	// A token swap leaves it in place.
	_ = ts.ReplaceAll(nil, nil)
	if ts.RateLimitConfig().Failures != 3 {
		t.Error("ReplaceAll reset the configuration")
	}
}

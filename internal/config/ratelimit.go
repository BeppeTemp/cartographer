package config

// auth.rate_limit: the brake on failed authentications (internal/auth owns the
// limiter; this file reads, bounds and validates its configuration).

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/BeppeTemp/cartographer/internal/auth"
)

// Bounds of auth.rate_limit.
const (
	MaxRateLimitFailures = 100000
	MinRateLimitWindow   = time.Second
	MaxRateLimitWindow   = 24 * time.Hour
)

// RateLimitSpec is auth.rate_limit. A zero Failures or Window reads as the
// default (Default fills them, a hand-built value may leave them out).
type RateLimitSpec struct {
	// Off turns the brake off (`auth.rate_limit: off`).
	Off      bool
	Failures int
	Window   time.Duration
	// SharedAddresses are CIDRs or addresses of peers shared by many users (a
	// reverse proxy, an ingress): never counted, never locked.
	SharedAddresses []string
}

// rawRateLimit is `off` or the mapping. The scalar form is kept in off/scalar
// by UnmarshalYAML; the fields carry the tags checkKnownKeys walks.
type rawRateLimit struct {
	scalar          string
	isScalar        bool
	Failures        *int     `yaml:"failures"`
	Window          *string  `yaml:"window"`
	SharedAddresses []string `yaml:"shared_addresses"`
}

func (r *rawRateLimit) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		r.isScalar, r.scalar = true, n.Value
		if n.Tag != "!!str" {
			r.scalar = "?" + n.Value // a bool or a number: refused by spec()
		}
		return nil
	case yaml.MappingNode:
		type plain rawRateLimit
		if err := n.Decode((*plain)(r)); err != nil {
			return fmt.Errorf("auth.rate_limit: %w", err)
		}
		return nil
	}
	return fmt.Errorf("auth.rate_limit: want off or a mapping of failures, window and shared_addresses")
}

// spec resolves the section over the defaults; every error names the key.
func (r *rawRateLimit) spec() (RateLimitSpec, error) {
	out := RateLimitSpec{Failures: DefaultRateLimitFailures, Window: DefaultRateLimitWindow}
	if r.isScalar {
		if r.scalar != "off" {
			return out, fmt.Errorf("auth.rate_limit: %q is not valid: write off or a mapping of failures, window and shared_addresses", strings.TrimPrefix(r.scalar, "?"))
		}
		out.Off = true
		return out, nil
	}
	if r.Failures != nil {
		if *r.Failures < 1 || *r.Failures > MaxRateLimitFailures {
			return out, fmt.Errorf("auth.rate_limit.failures: %d must be between 1 and %d", *r.Failures, MaxRateLimitFailures)
		}
		out.Failures = *r.Failures
	}
	if r.Window != nil {
		d, err := time.ParseDuration(strings.TrimSpace(*r.Window))
		if err != nil {
			return out, fmt.Errorf("auth.rate_limit.window: %w", err)
		}
		if d < MinRateLimitWindow || d > MaxRateLimitWindow {
			return out, fmt.Errorf("auth.rate_limit.window: %s must be between %s and %s", d, MinRateLimitWindow, MaxRateLimitWindow)
		}
		out.Window = d
	}
	if _, err := auth.ParseAddressList("auth.rate_limit.shared_addresses", r.SharedAddresses); err != nil {
		return out, err
	}
	out.SharedAddresses = r.SharedAddresses
	return out, nil
}

// validateRateLimit judges a compiled spec (a hand-built one included): zero
// numbers are the defaults, anything else must be in range.
func validateRateLimit(rl RateLimitSpec) error {
	if rl.Off {
		return nil
	}
	if rl.Failures < 0 || rl.Failures > MaxRateLimitFailures {
		return fmt.Errorf("auth.rate_limit.failures: %d must be between 1 and %d", rl.Failures, MaxRateLimitFailures)
	}
	if rl.Window != 0 && (rl.Window < MinRateLimitWindow || rl.Window > MaxRateLimitWindow) {
		return fmt.Errorf("auth.rate_limit.window: %s must be between %s and %s", rl.Window, MinRateLimitWindow, MaxRateLimitWindow)
	}
	if _, err := auth.ParseAddressList("auth.rate_limit.shared_addresses", rl.SharedAddresses); err != nil {
		return err
	}
	return nil
}
